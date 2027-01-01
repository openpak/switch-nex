// Package protocols implements the secure-stage NEX protocols the Switch
// titles call after login, with response behaviour matched to the working
// measured servers (OpenPak) title for title — see docs/parity.md
// for the comparison and the per-title provenance of every answer shape.
//
// Protocol IDs and method IDs follow the public NEX protocol definitions
// (Pretendo nex-protocols-go tables, recorded per fact in provenance); the
// response behaviour is what the games were measured working against.
package protocols

import (
	"fmt"
	"github.com/openpak/switch-nex/internal/connectivity"
	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/internal/scorestore"
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	emit "github.com/openpak/rewards-emit"
	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// Protocol IDs (NEX service protocols).
const (
	ProtoNatTraversal     uint16 = 0x03
	ProtoSecureConnection uint16 = 0x0B
	ProtoNotification     uint16 = 0x0E
	ProtoMatchMaking      uint16 = 0x15
	ProtoMessaging        uint16 = 0x17
	ProtoMessageDelivery  uint16 = 0x1B
	ProtoMatchMakingExt   uint16 = 0x32
	ProtoUtility          uint16 = 0x6E
	ProtoMatchmakeExt     uint16 = 0x6D
	ProtoRanking          uint16 = 0x70
	ProtoDataStore        uint16 = 0x73
	ProtoMatchmakeReferee uint16 = 0x78
	ProtoRanking2         uint16 = 0x7A
	ProtoPresence         uint16 = 0x79
)

// Env is one title's serving environment: identity of the server on the wire
// plus the title's state and behaviour hooks. One Env per title and play group.
type Env struct {
	ReviewGhost  func(owner, id uint64)
	OnSmashShare func(coredatastore.SmashSharedItem)
	// Assigned only at startup. An unlisted principal uses the standard environment.
	playGroups    map[uint64]*Env
	ModdedCourses CourseBoard

	Name string
	// DataStoreTrace logs every DataStore call with request and response
	// sizes only (datastore_trace.go). Per-title, from SWITCH_NEX_TRACE_DATASTORE.
	DataStoreTrace bool
	// Rewards reports server-observed facts (a course uploaded) to the rewards service. Nil
	// or disabled does nothing; it never blocks or fails a call.
	Rewards            *emit.Client
	Connectivity       *connectivity.Client
	connectivityLeases map[uint32]connectivity.Participant

	// UseRelay opts a title into native pair relays through the shared
	// connectivity service (see relay.go). Opt-in per title: whether a
	// stock client probes and uses an injected relay station is
	// client-measured, so a relay that nobody uses must not change
	// direct-only behaviour anywhere else.
	Network        NetworkCounters
	verified       atomic.Pointer[relaySnapshot]
	NativeProbe    NativeRelayDescriptor
	HarborLab      bool
	harborUsers    map[uint64]harborLogin
	harborPairs    map[[2]string]*harborPair
	lab            *nativeLab
	nativeRelay    *NativeRelayServer
	UseRelay       bool
	RelayProbeOnly bool // controlled client measurements, no forwarding
	relayLinks     map[uint32]map[string]*pairRelay

	// lanProbes records, per directed pair "caller>peer", when the caller last
	// had its LAN station pushed to that peer. A same-LAN public push is only
	// withheld when this exists: the peer must never be left with no probe.
	lanProbes map[string]time.Time

	// mu serialises the title's secure stage: every Dispatch and every
	// Disconnected. Gatherings are shared between connections and their
	// fields are not individually locked, so a disconnect tearing a player
	// out of a session raced the handlers reading it.
	mu sync.Mutex

	// StationURL parameters for the secure endpoint handed out at login.
	StationAddress string
	SecurePort     uint16
	SecurePID      uint64 // station URL PID= (2 for every title)

	// StationScheme is the station URL scheme this title's console parses,
	// "prudp" or the secure "prudps". It is part of the string, so it is per
	// title and not a constant.
	StationScheme string

	// Pia is the public-station shape Register hands back, following the
	// title's Pia version (see PiaStationShape).
	Pia PiaStationShape

	// LoginExStructured selects what TicketGranting method 2 answers.
	//
	// Two OpenPak lineages disagree about this and both cite console
	// evidence about these same titles, so it is a switch rather than a
	// decision (docs/login-shape-conflict.md):
	//
	//   false — the flat layout: u32 retval, PID, ticket, RVConnectionData
	//           structure, message, source key. What this lineage serves and
	//           what production runs.
	//   true  — the same ValidateAndRequestTicketResult structure method 6
	//           returns. What platforms/wiiu-3ds/games/nex serves.
	//
	// The two are easy to confuse because the flat retval 0x00010001 is the
	// bytes 01 00 01 00, which reads convincingly as a version byte followed
	// by a length. Only a console can say which is right.
	LoginExStructured bool

	// SourceKeyBytes is the per-login kerberos source key size. 32 on Switch
	// generally (MK8D, MPS, ACNH, LM3, S2, SMM2 measured), 16 attested for
	// SMB35 against the measured server — the length is per-title, not a protocol
	// constant (see platforms/wiiu-3ds/games/nex provenance).
	SourceKeyBytes int

	// Matchmaking state (nil when the title registers no matchmaking).
	Match *MatchmakingStore

	// Utility behaviour hooks. Nil hooks fall back to the measured server answers:
	// empty settings maps, a process-local unique-ID counter, PID-derived tag.
	// IntegerSettings overrides GetIntegerSettings per index. It returns the
	// settings map plus an error code: 0 answers the map (empty maps are a
	// real answer), nonzero answers that RMC error — SMB35's tuning table
	// answers Core::InvalidArgument for unknown indices.
	IntegerSettings func(index uint32) (map[uint16]uint32, uint32)

	// OnlinePlayersOverride, when set (tests), overrides Env.OnlinePlayers.
	OnlinePlayersOverride func() int

	// ForceOpenParticipation implements the Mario Tennis Aces fix measured on
	// the measured server (sessions arrive closed and deadlock two searchers
	// — the fix opens every session at create time).
	ForceOpenParticipation bool

	// HoldForOpening makes an auto-match search wait, up to this long, for a
	// room an earlier search just created and that is not open yet, instead
	// of creating a second room beside it. For titles whose host opens its
	// room itself a couple of seconds after creating it (so ForceOpen cannot
	// be used: a joiner would get the host's placeholder station); zero keeps
	// the room invisible to searches until it opens.
	HoldForOpening time.Duration

	// FindByParticipant serves real results from 0x6D/0x33. Off by default:
	// the titles that do not use the method start up against an empty list,
	// and a populated one changes what they do at boot.
	FindByParticipant bool

	// SanitizeDetailFind implements Mario Party Superstars behaviour:
	// FindMatchmakeSessionByGatheringIDDetail is answerable by anyone holding
	// the gathering ID, so SessionKey and UserPassword are stripped.
	SanitizeDetailFind bool

	// FinalizeCreateSession applies the create-time normalisation measured on
	// the measured server for Clubhouse Games (measured working there):
	// bound unbounded sessions, count the host as the first participant, mint
	// a 32-byte session key, stamp the start time, and — with
	// ForceOpenParticipation — mark the session open and active.
	FinalizeCreateSession bool

	// FinalizeParams adds the matchmake-param normalisation to the above:
	// pad attributes to 6 and stamp `@SR`=true / `@GIR`=3. Measured on the
	// measured server for Clubhouse Games (and tolerated by MK8D, Golf and Kirby),
	// but ACNH's binary knows `@SR` and has never heard of `@GIR`: foreign
	// keys in its sessions break its parse (2306-0116 on a Dodo-code browse
	// result, 2026-09-21). Off unless the title was measured with them.
	FinalizeParams bool

	// MatchModeAttribute matches auto-match rooms on the search criteria's
	// primary option (GameMode plus the first attribute string) instead of
	// taking any open room. Golf-only: its ranked queues share every server
	// field except the criteria, and the later attributes are per-player
	// settings that never agree between two players.
	MatchModeAttribute bool

	// JoinEchoSession answers the join family with the full session instead
	// of a bare bool. The client builds its P2P mesh from the echoed
	// participation count, which must report the PRE-join value for a newly
	// joined caller (Clubhouse Games measured working this way).
	JoinEchoSession bool

	// JoinRecapParticipate sends the measured server's explicit-join notification
	// set instead of the auto-match one: Participate (3001) about the joiner
	// to every participant INCLUDING the joiner, then a recap Participate
	// per pre-existing participant to the joiner, so it learns who is
	// already in the session. ACNH's Pia waits on that recap to build its
	// mesh: without it the visitor sits ten seconds after the join, sends
	// EndParticipation and shows "A communication error has occurred"
	// (console-measured 2026-09-22, Ryujinx visiting NMT18). Deluxe 4.0 also needs
	// the recap on room ID joins. Auto-match notifications are separate.
	JoinRecapParticipate bool

	// JoinMutePushes seats the joiner without any notification at all: no
	// recap, no default pairing. Diagnostic only — PICO PARK rejects every
	// join in under two seconds with either reply shape and either pairing,
	// so the pushes themselves are the remaining join-time suspect.
	JoinMutePushes bool

	// ParticipateDelay holds back every Participate (3001) push by this long.
	// Super Mario 3D World + Bowser's Fury was measured working on the
	// measured server with a 100 ms delay.
	ParticipateDelay time.Duration

	// sent, when set, sees every notification as it is pushed (tests).
	sent func(pid uint64, event notificationEvent)

	// friends is each principal's friend list as of its last login (nx-baas
	// answers it with the identity). notifData is what each principal last
	// published per notification type (MatchmakeExtension 0x09), the source
	// of the "visit a friend" menu (0x0A/0x0D). friends is in memory (refilled at
	// login from nx-baas); notifData is written through to the score store's blob table.
	friendsMu sync.Mutex
	friends   map[uint64][]uint64
	notifData map[uint64]map[uint32]notificationEvent

	// appVersions is each principal's installed title version as of its last
	// login (appversion.go). Matchmaking keeps different versions apart.
	appVersions sync.Map // uint64 -> string

	// DataStore mode. dsOff: not registered. dsStub: measured-level answers
	// (empty lists, NotFound on GetMeta, real data IDs from PostMetaBinary).
	// dsBalloonErrors: Super Mario Odyssey's balloon methods (0x73.0x2F-0x35)
	// answer Core::NotImplemented. dsSMM2: Super Mario Maker 2's title
	// methods (0x30 GetUsers etc.) answer with measured shapes.
	// dsClubhouse: Clubhouse Games' account-setup answers — GetPersistenceInfos
	// (0x1E) empty + NotFound per slot, GetMeta NotFound, everything else a
	// bare empty list. See the DSMode table for the per-title shapes.
	DataStore DSMode

	// Ranking present (0x70). Ranking2/Referee/Messaging/Presence are keyed
	// off their own flags so the registry stays declarative.
	Ranking          bool
	Ranking2         bool // SMB35
	MatchmakeReferee bool // SMB35
	MessageDelivery    bool // SMB35, Minecraft Legends
	MessageDeliveryAck bool // return empty RMC success on 0x1B.0x1 (NEX 4.6 DeliverMessage waits on CallContext)
	Presence         bool // LM3 0x79
	Eagle            bool // SMB35 lobby/referee variant; gameplay travels through Eagle

	// Eagle hooks are installed only when the SMB35 gameplay listener is up.
	// Ticket returns a relay URL and a per-player token for a real participant.
	EagleTicket func(gid uint32, pid uint64) (url, token string, err error)
	EagleLeave  func(gid uint32, pid uint64)
	EagleClose  func(gid uint32)

	// StrikersInit serves Mario Strikers' bring-up table on the five protocols
	// its Pia interrogates at startup (see strikers.go).
	StrikersInit bool

	// internal state
	dataID      atomic.Uint64
	push        pusher
	nat         natStore
	codes       codeStore
	tournaments tournamentStore
	referee     roundStore
	ranking     rankingStore
	festivals   festivalStore    // Splatoon 2 Splatfest tallies (splatoon2_fest.go)
	s2Ranking   s2RankingStore   // Splatoon 2 League, X Power & Event Match (splatoon2_ranking.go)
	s2Companion s2CompanionStore // Splatoon 2 Anemo gear orders & PlayLog history (splatoon2_anemo.go)
	armsFests   armsFestaStore  // ARMS Party Crash schedules & DataStore ratings (arms_festa.go)
	t99Events   t99EventStore   // Tetris 99 Maximus Cup round participants (t99_events.go)
	smb35Events smb35EventStore // SMB35 Special Battle round participants (smb35_referee.go)
	r2common    r2CommonStore
	smoBufs     smoBufStore     // SMO Luigi's Balloon World buffer queues (smo_datastore.go)
	now         func() time.Time // optional clock override for tests
	persistOnce sync.Once // loads the durable copies of the stores above (persist.go)
	smm2        smm2Store

	// SMM2 and SMM2Blobs, both set, give Super Mario Maker 2 durable users and
	// course storage (smm2_courses.go). Unset, profiles stay in memory and every
	// course list is empty.
	SMM2      SMM2Backend
	SMM2Blobs SMM2Blobs

	// AccountName, when set, answers the OpenPak display name of a NEX PID that has proven its login
	// in this process. SMM2 prefers it over the maker name the game sent (card openpak/prds#131): the
	// account is the source of a player's name, the stored maker name is only the fallback for a maker
	// who is not signed in. Nil or "" means no account name is known.
	AccountName func(pid uint64) string

	// MK8D (and MK8DBlobs for ghost bodies) give Mario Kart 8 Deluxe durable
	// rankings, competitions and ghosts (mk8d.go). Unset: empty boards.
	MK8D      MK8DBackend
	MK8DBlobs MK8DBlobs

	// Scores keeps the scores of the generic Ranking (UploadScore, UploadScorePack), Ranking2
	// (PutScore) and the Splatoon 2 Splatfest contributions per player, best per board, and
	// feeds the rankings contract (scores.go). Nil: scores are acknowledged and dropped.
	// Mario Kart 8 Deluxe keeps its own store (MK8D) and leaves this nil.
	Scores *scorestore.Store

	// CoreDataStore, when set (SWITCH_NEX_CORE_STORAGE=datastore), serves standard NEX
	// DataStore (0x73) methods through OpenPak's core title-storage service. Nil leaves the
	// title's existing local/stub DataStore behaviour untouched.
	CoreDataStore *coredatastore.Store
}

// DSMode selects the DataStore behaviour.
type DSMode int

// DataStore behaviour levels.
const (
	DSOff           DSMode = iota
	DSEmptyList            // GetMeta -> NotFound, everything else a bare empty list
	DSEmptySuccess         // every method, GetMeta included, answers an empty body
	DSStub                 // + real data IDs from PostMetaBinary, search ranges
	DSBalloonErrors        // + title balloon methods answer NotImplemented (SMO)
	DSSMM2                 // + SMM2 user profiles and empty Course World lists (smm2.go)
	DSClubhouse            // account-setup answers: GetPersistenceInfos empties + per-slot NotFound
	DSMK8D                 // + time-trial ghosts when a store is attached (mk8d_datastore.go), else DSStub
)

// ForPlayer routes every request, including direct joins and disconnects.
func (e *Env) ForPlayer(pid uint64) *Env {
	if group := e.playGroups[pid]; group != nil {
		return group
	}
	return e
}

// BindPlayGroups also partitions server-initiated notifications and NAT probes.
func (e *Env) BindPlayGroups(groups map[uint64]*Env, endpoint *prudplite.Endpoint) {
	e.playGroups = groups
	e.push.allowed = func(pid uint64) bool { return groups[pid] == nil }
	for _, group := range groups {
		if group.push.allowed != nil {
			continue
		}
		group.BindPush(endpoint)
		group.push.allowed = func(pid uint64) bool { return groups[pid] == group }
		if e.nativeRelay != nil {
			group.nativeRelay = e.nativeRelay
		}
	}
}

// BindPush attaches the title's secure endpoint so the server can originate
// RMC requests on it (notification events, NAT probe relays).
func (e *Env) BindPush(endpoint *prudplite.Endpoint) { e.push.bind(endpoint) }

// OnlinePlayers returns the number of distinct authenticated principals
// currently connected to this title's secure endpoint (within this play group).
// Safe to call while e.mu is held.
func (e *Env) OnlinePlayers() int {
	if e.OnlinePlayersOverride != nil {
		return e.OnlinePlayersOverride()
	}
	return e.push.connectedCount()
}

// NewEnv builds a title environment.
func NewEnv(name, stationAddress string, portBase int) *Env {
	e := &Env{
		Name:           name,
		StationAddress: stationAddress,
		SecurePort:     uint16(portBase + 1),
		SecurePID:      2,
		SourceKeyBytes: 32,
		StationScheme:  "prudp",
		Pia:            Pia519(),
	}
	// Data ids start from the clock, so a restart never hands out an id a
	// client was already given before it.
	e.dataID.Store(uint64(time.Now().Unix()) << 20)
	return e
}

// SetFriends records a principal's friends, as resolved at login. The list
// is a snapshot: a friend added mid-session shows up at the next login.
func (e *Env) SetFriends(pid uint64, friends []uint64) {
	e.friendsMu.Lock()
	defer e.friendsMu.Unlock()
	if e.friends == nil {
		e.friends = map[uint64][]uint64{}
	}
	e.friends[pid] = append([]uint64(nil), friends...)
}

// FriendPIDs answers a principal's friends; nobody when unknown (fails closed).
func (e *Env) FriendPIDs(pid uint64) []uint64 {
	e.friendsMu.Lock()
	defer e.friendsMu.Unlock()
	return e.friends[pid]
}

// IsFriend reports whether a and b list each other as friends in their latest
// nx-baas login snapshots. Fails closed when neither snapshot contains the peer.
func (e *Env) IsFriend(a, b uint64) bool {
	if a == 0 || b == 0 {
		return false
	}
	e.friendsMu.Lock()
	defer e.friendsMu.Unlock()
	for _, f := range e.friends[a] {
		if f == b {
			return true
		}
	}
	for _, f := range e.friends[b] {
		if f == a {
			return true
		}
	}
	return false
}

func (e *Env) putNotifData(pid uint64, ev notificationEvent) {
	e.hydrate()
	e.keepNotif(pid, ev)
	e.friendsMu.Lock()
	defer e.friendsMu.Unlock()
	if e.notifData == nil {
		e.notifData = map[uint64]map[uint32]notificationEvent{}
	}
	if e.notifData[pid] == nil {
		e.notifData[pid] = map[uint32]notificationEvent{}
	}
	e.notifData[pid][ev.Type] = ev
}

func (e *Env) notifDataOf(pid uint64, typ uint32) (notificationEvent, bool) {
	e.hydrate()
	e.friendsMu.Lock()
	defer e.friendsMu.Unlock()
	ev, ok := e.notifData[pid][typ]
	return ev, ok
}

// SecureStationURL renders the secure station URL this title hands out.
func (e *Env) SecureStationURL() string {
	u := switchnex.NewScheme(e.StationScheme, e.StationAddress, e.SecurePort)
	u.SetInt("PID", e.SecurePID)
	return u.String()
}

// Dispatch routes one secure-stage RMC request to the title's protocol set.
// Unknown protocols answer Core::NotImplemented and are logged — the game
// tells us the backlog.
func Dispatch(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	if env.Match != nil && msg.Protocol == ProtoMatchmakeExt && (msg.MethodID == 0x03 || msg.MethodID == 0x28) {
		return handleAutoMatchmake(env, c, msg, true)
	}
	env.mu.Lock()
	defer env.mu.Unlock()
	// Lease refresh is skipped for calls that replace the candidate set, so a
	// route update never renews an obsolete mapping first.
	updatesStations := msg.Protocol == ProtoSecureConnection && (msg.MethodID == 1 || msg.MethodID == 4 || msg.MethodID == 7)
	if !updatesStations {
		if err := env.ensureStationLease(c); err != nil {
			return errorResp(msg, rmc.ResultServiceUnavailable)
		}
	}
	h, ok := handlersFor(env)[msg.Protocol]
	if !ok {
		log.Printf("[%s] secure unimplemented proto=0x%X method=0x%X (%dB)", env.Name, msg.Protocol, msg.MethodID, len(msg.Body))
		return rmc.EncodeError(msg.Protocol, msg.CallID, rmc.ResultNotImplemented)
	}
	return h(env, c, msg)
}

// handler is one protocol's method dispatcher.
type handler func(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte

// handlersFor assembles the title's protocol set. Built per dispatch call —
// the map is tiny and this keeps every title's set declarative in one place.
func handlersFor(env *Env) map[uint16]handler {
	h := map[uint16]handler{
		ProtoSecureConnection: secureConnectionHandler,
		ProtoUtility:          utilityHandler,
		ProtoNotification:     notificationHandler,
		ProtoMessaging:        messagingHandler,
	}
	if env.MessageDelivery {
		h[ProtoMessageDelivery] = messageDeliveryHandler
	}
	if env.Match != nil {
		h[ProtoMatchMaking] = matchMakingHandler
		h[ProtoMatchMakingExt] = matchMakingExtHandler
		h[ProtoMatchmakeExt] = matchmakeExtHandler
		h[ProtoNatTraversal] = natTraversalHandler
	}
	if env.DataStore != DSOff || env.CoreDataStore != nil {
		h[ProtoDataStore] = dataStoreHandler
		if env.DataStoreTrace {
			h[ProtoDataStore] = tracedDataStore(dataStoreHandler)
		}
	}
	if env.Ranking {
		h[ProtoRanking] = rankingHandler
	}
	if env.Ranking2 {
		h[ProtoRanking2] = ranking2Handler
	}
	if env.MatchmakeReferee {
		h[ProtoMatchmakeReferee] = refereeHandler
	}
	if env.Presence {
		h[ProtoPresence] = presenceHandler
	}
	if env.StrikersInit {
		// The bring-up shapes win over the generic handlers for exactly the
		// protocols this title interrogates at boot. When DataStore is opted into
		// title-storage, keep dataStoreHandler on ProtoDataStore.
		for _, proto := range []uint16{ProtoUtility, ProtoDataStore, ProtoRanking2, ProtoMatchmakeReferee, ProtoPresence} {
			if proto == ProtoDataStore && env.CoreDataStore != nil {
				continue
			}
			h[proto] = strikersHandler(proto)
		}
	}
	return h
}

var protoNames = map[uint16]string{
	ProtoNatTraversal: "NATTraversal", ProtoSecureConnection: "SecureConnection",
	ProtoNotification: "Notification", ProtoMatchMaking: "MatchMaking",
	ProtoMessaging: "Messaging", ProtoMessageDelivery: "MessageDelivery",
	ProtoMatchMakingExt: "MatchMakingExt", ProtoUtility: "Utility",
	ProtoMatchmakeExt: "MatchmakeExtension", ProtoRanking: "Ranking",
	ProtoDataStore: "DataStore", ProtoMatchmakeReferee: "MatchmakeReferee",
	ProtoRanking2: "Ranking2", ProtoPresence: "Presence",
}

// Served lists the secure-stage protocols env answers, by id — what the
// dispatcher routes, so a dump built on it cannot drift from what is served.
func Served(env *Env) []string {
	h := handlersFor(env)
	ids := make([]int, 0, len(h))
	for id := range h {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = fmt.Sprintf("0x%02X %s", id, protoNames[uint16(id)])
	}
	return out
}

func (m DSMode) String() string {
	return [...]string{"off", "empty-list", "empty-success", "stub", "balloon-errors", "smm2", "clubhouse", "mk8d"}[m]
}

// success frames an RMC success response for the request's protocol.
func success(msg *rmc.RMCMessage, body []byte) []byte {
	return rmc.EncodeSuccess(msg.Protocol, msg.CallID, msg.MethodID, body)
}

// errorResp frames an RMC error response for the request's protocol.
func errorResp(msg *rmc.RMCMessage, code uint32) []byte {
	return rmc.EncodeError(msg.Protocol, msg.CallID, code)
}

// notImplemented logs the miss and answers Core::NotImplemented — the game
// tells us the backlog.
func notImplemented(env *Env, msg *rmc.RMCMessage) []byte {
	log.Printf("[%s] proto=0x%X method=0x%X (%dB): NotImplemented", env.Name, msg.Protocol, msg.MethodID, len(msg.Body))
	return errorResp(msg, rmc.ResultNotImplemented)
}
