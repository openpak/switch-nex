#!/usr/bin/env python3
"""Compare bounded native-lab runs. Ignore unrelated log fields and lines."""
import argparse
import collections
import json
import re


def summarize(lines):
    methods = collections.Counter()
    sizes = collections.Counter()
    sources, sockets, players, seen = set(), set(), set(), set()
    fingerprints = set()
    first_rpc = first_udp = None
    packets = 0
    for line in lines:
        _, marker, record = line.partition("] native-lab ")
        if not marker:
            continue
        fields = dict(re.findall(r"(\w+)=([a-f0-9]+)\b", record))
        stamp = fields.get("elapsed_us", "")
        size = fields.get("bytes", "")
        if not stamp.isdecimal() or not size.isdecimal():
            continue
        if "rpc" in fields and fields["rpc"].isdecimal():
            method = int(fields["rpc"])
            methods[method] += 1
            if method == 6 and first_rpc is None:
                first_rpc = int(stamp)
            if "source" in fields:
                sources.add(fields["source"])
            if "player" in fields:
                players.add(fields["player"])
        elif "udp " in record and {"source", "socket", "fingerprint"} <= fields.keys():
            if first_udp is None:
                first_udp = int(stamp)
            packets += 1
            sizes[int(size)] += 1
            seen.add(fields["source"])
            sockets.add(fields["socket"])
            fingerprints.add((fields["socket"], fields["fingerprint"]))
    return {
        "rpc_counts": dict(methods),
        "players": len(players),
        "udp_packets": packets,
        "udp_sizes": dict(sizes),
        "udp_sockets": len(sockets),
        "source_addresses_seen_on_both_transports": len(sources & seen),
        "repeated_datagrams_on_same_socket": packets - len(fingerprints),
        "first_udp_minus_first_method6_us": (
            first_udp - first_rpc if first_rpc is not None and first_udp is not None else None
        ),
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("runs", type=argparse.FileType("r"), nargs="+")
    print(json.dumps([summarize(run) for run in parser.parse_args().runs], indent=2))
