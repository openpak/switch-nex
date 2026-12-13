#!/usr/bin/env bash
# go test -exec wrapper. Each invocation gets its own user, PID and network
# namespaces. No named network namespaces, sudo, host interfaces or host rules.
set -euo pipefail
: "${HARBOR_ROUTE_CLIENT:?set the path to harbor_relay_route_check}"
exec unshare -Urnpf --mount-proc bash -eu -o pipefail -c '
[[ $$ == 1 ]] || exit 1
ip link set lo up
ip addr add 10.77.0.1/32 dev lo
sysctl -qw net.ipv4.ip_forward=1
for i in 1 2; do
    unshare -n sleep 120 &
    pid=$!
    for attempt in {1..100}; do
        [[ $(readlink /proc/$pid/ns/net) != $(readlink /proc/self/ns/net) ]] && break
        sleep 0.01
    done
    [[ $(readlink /proc/$pid/ns/net) != $(readlink /proc/self/ns/net) ]]
    export "LAB_CLIENT_$i=$pid"
    ip link add "gateway$i" type veth peer name "peer$i" netns "$pid"
    ip addr add "10.77.$i.1/24" dev "gateway$i"
    ip link set "gateway$i" up
    run=(nsenter -t "$pid" -n)
    "${run[@]}" ip link set lo up
    "${run[@]}" ip link set "peer$i" up
    "${run[@]}" ip addr add "10.77.$i.2/24" dev "peer$i"
    "${run[@]}" ip route add default via "10.77.$i.1"
    "${run[@]}" nft add table ip lab
    # Discard the first proof datagram from each client. Retries must
    # recover before the matchmaking proof deadline.
    "${run[@]}" nft "add chain ip lab output { type filter hook output priority filter; }"
    "${run[@]}" nft add rule ip lab output ip daddr 10.77.0.1 meta l4proto udp numgen inc mod 65536 0 counter drop
    "${run[@]}" nft "add chain ip lab post { type nat hook postrouting priority srcnat; }"
    "${run[@]}" nft add rule ip lab post ip daddr 10.77.0.1 meta l4proto udp counter snat to "10.77.$i.2:4000$i"
    "${run[@]}" tc qdisc add dev "peer$i" root netem delay 10ms
done
# Verify both routes first, then isolate the players. The service is local
# to the router, so these rules only remove the direct client path.
for pair in "1 2" "2 1"; do
    read -r a b <<<"$pair"
    var=LAB_CLIENT_$a
    nsenter -t "${!var}" -n ping -c1 -W1 "10.77.$b.2" >/dev/null
done
nft add table inet lab
nft "add chain inet lab forward { type filter hook forward priority filter; policy drop; }"
if nsenter -t "$LAB_CLIENT_1" -n ping -c1 -W1 10.77.2.2 >/dev/null; then exit 1; fi
export LAB_RELAY_IP=10.77.0.1
"$@"
for pid in "$LAB_CLIENT_1" "$LAB_CLIENT_2"; do
    nsenter -t "$pid" -n nft list chain ip lab output | grep "counter packets 1 "
    nsenter -t "$pid" -n nft list chain ip lab post | grep -E "counter packets [1-9]"
done
' bash "$@"
