// Super Mario Maker 2's DataStore title methods (0x73, DSSMM2): the user
// profile the title menu and Course World read first, and fallback answers
// for lists the durable course handlers do not serve.
//
// Shapes are kinnay's NintendoClients datastore_smm2 definitions and the wiki's
// Data-Store-Protocol-(SMM-2) page; which methods the console calls, and which
// answers it accepted, come from earlier research notes (facts only).
//
// Boot asks GetUsers (0x30) for the caller's own profile. A player who never
// registered gets NotFound and, on first entering Course World, picks a Mii,
// which sends RegisterUser (0x2F) and asks GetUsers again: that second answer
// must carry the profile just registered. The durable store backs the profile
// cache when configured. Course operations live in smm2_courses.go.
package protocols

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"strings"
	"sync"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// resultSuccess is Core::Success as it travels inside a List<Result>.
const resultSuccess uint32 = 0x00010001

// resultNotFoundInList is DataStore::NotFound inside a List<Result>: the raw
// code with its error bit. (The RMC error path adds the bit itself.)
const resultNotFoundInList = rmc.ResultDataStoreNotFound | rmc.ErrorCodeBit

// SyncUserProfileParam (+0xe8) change bitmask verified in SMM2 v3.0.3 exefs/main
// (0x14cf3ac..0x14cf3f0, 0x152ba5c..0x152baa0, 0x15361cc, 0x1536d8c).
const (
	smm2SyncFlagUsername uint32 = 1 << 0 // 0x001
	smm2SyncFlagClothes  uint32 = 1 << 1 // 0x002
	smm2SyncFlagMii      uint32 = 1 << 2 // 0x004
	smm2SyncFlagRegion   uint32 = 1 << 3 // 0x008
	smm2SyncFlagCountry  uint32 = 1 << 4 // 0x010
	smm2SyncFlagComments uint32 = 1 << 5 // 0x020
	smm2SyncFlagTags     uint32 = 1 << 6 // 0x040
	smm2SyncFlagDevice   uint32 = 1 << 7 // 0x080
	smm2SyncFlagV1Bool   uint32 = 1 << 8 // 0x100
)

// smm2User is one registered maker.
type smm2User struct {
	Name            string
	Clothes         [4]uint16 // UnknownStruct1: pose, hat, shirt, pants
	Mii             []byte
	Region          uint8 // SMM2 region id: 0=Asia, 1=Americas, 2=Europe, 3=Other
	Language        uint8 // SMM2 RegionLanguageType (0..15) sent by RegisterUser/SyncUserProfile
	Country         string
	Device          string
	CommentsEnabled *bool // nil defaults to true
	TagsEnabled     *bool // nil defaults to true
}

// SMM2RegionFromProfile derives SMM2's 4-region leaderboard/search ID
// (0=Asia, 1=Americas, 2=Europe, 3=Other) from an ISO 3166-1 alpha-2 country
// code, falling back to SMM2's RegionLanguageType (0..15, v3.0.3 @ 0x281120)
// when country is empty.
func SMM2RegionFromProfile(country string, lang uint8) uint8 {
	switch strings.ToUpper(strings.TrimSpace(country)) {
	case "JP", "KR", "HK", "TW", "CN", "SG", "MY", "TH", "PH", "ID", "VN",
		"IN", "MO", "KH", "LA", "MM", "BN", "MN", "KP", "BD", "LK", "NP", "PK", "KZ":
		return 0 // Asia
	case "US", "CA", "MX", "BR", "AR", "CL", "CO", "PE", "VE", "EC", "BO",
		"PY", "UY", "CR", "PA", "GT", "HN", "SV", "NI", "DO", "PR", "CU",
		"JM", "TT", "BS", "BB", "BZ", "GY", "SR", "HT", "AW", "CW", "AG",
		"DM", "GD", "KN", "LC", "VC", "BM", "KY", "TC", "VG", "VI", "AI", "MS":
		return 1 // Americas
	case "GB", "IE", "FR", "DE", "ES", "IT", "NL", "BE", "LU", "PT", "AT",
		"CH", "SE", "NO", "DK", "FI", "IS", "PL", "CZ", "SK", "HU", "RO",
		"BG", "GR", "HR", "SI", "EE", "LV", "LT", "CY", "MT", "RU", "UA",
		"BY", "RS", "BA", "ME", "MK", "AL", "MD", "GE", "AM", "AZ", "TR",
		"AD", "MC", "SM", "VA", "LI", "GI", "FO", "JE", "GG", "IM", "XK":
		return 2 // Europe
	case "":
		switch {
		case lang == 0 || (lang >= 13 && lang <= 15):
			return 0 // JPja, KRko, CNzh, TWzh -> Asia
		case lang >= 1 && lang <= 4:
			return 1 // USen, USfr, USes, USpt -> Americas
		case lang >= 5 && lang <= 12:
			return 2 // EUen..EUru -> Europe
		default:
			return 3 // Other
		}
	default:
		return 3 // Other (AU, NZ, ZA, Middle East, Africa, etc.)
	}
}

func (u *smm2User) commentsOn() bool {
	return u == nil || u.CommentsEnabled == nil || *u.CommentsEnabled
}

func (u *smm2User) tagsOn() bool {
	return u == nil || u.TagsEnabled == nil || *u.TagsEnabled
}

type smm2Store struct {
	follows map[[2]uint64]bool
	mu      sync.Mutex
	users   map[uint64]*smm2User
	runs    map[*prudplite.Connection]*smm2Run
}

func (s *smm2Store) get(pid uint64) (*smm2User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.users[pid]
	return u, ok
}

func (s *smm2Store) put(pid uint64, u *smm2User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.users == nil {
		s.users = map[uint64]*smm2User{}
	}
	s.users[pid] = u
}

// makerCodeAlphabet is the 30 characters SMM2 maker and course codes use.
const makerCodeAlphabet = "0123456789BCDFGHJKLMNPQRSTVWXY"

// makerCode is a player's 9-character maker id, derived from the PID so it
// is the same on every session and after a restart.
func makerCode(pid uint64) string {
	h := sha256.Sum256(binary.LittleEndian.AppendUint64([]byte("openpak-smm2-maker:"), pid))
	n := binary.LittleEndian.Uint64(h[:8])
	b := make([]byte, 9)
	for i := range b {
		b[i] = makerCodeAlphabet[n%uint64(len(makerCodeAlphabet))]
		n /= uint64(len(makerCodeAlphabet))
	}
	return string(b)
}

// smm2DataStore serves the DSSMM2 methods it knows and reports whether it
// answered; everything else falls through to the generic DataStore switch.
func smm2DataStore(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) ([]byte, bool) {
	if body, ok := smm2CourseMethods(env, c, msg); ok {
		return body, true
	}
	r := rmc.NewReader(msg.Body)
	switch msg.MethodID {
	case 0x7B, 0x7C: // FollowUser and UnfollowUser carry the target PID only.
		target, err := r.U64()
		if err != nil || r.Remaining() != 0 || target == 0 || c.PID == 0 || target == c.PID {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		follow := msg.MethodID == 0x7B
		if follow {
			if _, ok := env.getSMM2User(target); !ok {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
			if _, ok := env.getSMM2User(c.PID); !ok {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
		}
		if env.SMM2 != nil {
			ctx, cancel := ctxDB()
			defer cancel()
			if err := env.SMM2.SetFollow(ctx, c.PID, target, follow); err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if follow {
				if full, ok := env.SMM2.(SMM2FullBackend); ok {
					_ = full.AddNotification(ctx, SMM2Notification{
						Recipient: target, Actor: c.PID, Kind: 4,
					})
				}
			}
		} else {
			env.smm2.mu.Lock()
			if env.smm2.follows == nil {
				env.smm2.follows = make(map[[2]uint64]bool)
			}
			key := [2]uint64{c.PID, target}
			if follow {
				env.smm2.follows[key] = true
			} else {
				delete(env.smm2.follows, key)
			}
			env.smm2.mu.Unlock()
		}
		return success(msg, nil), true

	case 0x3B, 0x97: // 59 UpdateLastLoginTime, 151 LoginCheck
		if env.SMM2 != nil && c.PID != 0 {
			ctx, cancel := ctxDB()
			defer cancel()
			_ = env.SMM2.TouchUser(ctx, c.PID)
		}
		return success(msg, nil), true

	case 0x7D: // GetNewNotification: NewNotification{bool, bool, bool} (3.0.3 @ 0x5ef890).
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var hasNotif, hasNews, hasEvent bool
		if full, ok := env.SMM2.(SMM2FullBackend); ok && c.PID != 0 {
			ctx, cancel := ctxDB()
			defer cancel()
			var err error
			hasNotif, hasNews, hasEvent, err = full.HasUnreadNotifications(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.Bool(hasNotif)
			w.Bool(hasNews)
			w.Bool(hasEvent)
		})
		return success(msg, w.Bytes()), true

	case 0x98: // UpdateLastLoginInfo: the 3.0.3 request carries nine opaque bytes.
		// Never use client-supplied data to identify a maker or set the clock.
		if r.Remaining() != 9 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if env.SMM2 != nil {
			ctx, cancel := ctxDB()
			defer cancel()
			if err := env.SMM2.TouchUser(ctx, c.PID); err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		return success(msg, nil), true

	case 0x19: // PrepareGetObject: no objects stored, so nothing to fetch
		return errorResp(msg, rmc.ResultDataStoreNotFound), true

	case 0x2F: // RegisterUser(RegisterUserParam) -> empty
		u, err := readSMM2Profile(r, false)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		env.putSMM2User(c.PID, u)
		return success(msg, nil), true

	case 0x30: // GetUsers(GetUsersParam) -> (List<UserInfo>, List<Result>)
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		pids, err := readPIDList(p)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if len(pids) == 0 { // an empty list asks for the caller's own profile
			pids = []uint64{c.PID}
		}
		ctx, cancel := ctxDB()
		defer cancel()
		stats := env.smm2UserStats(ctx, pids)
		found := rmc.NewWriter()
		results := rmc.NewWriter()
		n := 0
		results.List(len(pids))
		for _, pid := range pids {
			u, ok := env.getSMM2User(pid)
			if !ok {
				results.U32(resultNotFoundInList)
				continue
			}
			if st, hasSt := stats[pid]; hasSt {
				writeSMM2UserInfoWithStats(found, pid, u, st)
			} else {
				writeSMM2UserInfo(found, pid, u, env.smm2Posted(pid))
			}
			results.U32(resultSuccess)
			n++
		}
		w := rmc.NewWriter()
		w.List(n)
		w.Raw(found.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true

	case 0x31: // SyncUserProfile(SyncUserProfileParam) -> SyncUserProfileResult
		sp, err := readSMM2SyncProfile(r)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		old, ok := env.getSMM2User(c.PID)
		if !ok {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		u := sp.user
		u.Device = old.Device
		// Only overwrite comment/tag preferences when the client explicitly marks
		// them changed in SyncUserProfileParam.sync_flags (+0xe8). On normal login
		// syncs (bits 0x20/0x40 unset), preserve the server's values so SyncUserProfileResult
		// acts as the source of truth and heals any stale local save flags.
		commOn := old.commentsOn()
		if sp.hasPrefs && sp.syncFlags&smm2SyncFlagComments != 0 {
			commOn = sp.commentsOn
		}
		tagsOn := old.tagsOn()
		if sp.hasPrefs && sp.syncFlags&smm2SyncFlagTags != 0 {
			tagsOn = sp.tagsOn
		}
		u.CommentsEnabled = &commOn
		u.TagsEnabled = &tagsOn
		env.putSMM2User(c.PID, u)
		if full, ok := env.SMM2.(SMM2FullBackend); ok {
			ctx, cancel := ctxDB()
			defer cancel()
			_ = full.UpdateUserPrefs(ctx, c.PID, commOn, tagsOn)
		}
		resVer := uint8(0)
		if sp.ver >= 1 {
			resVer = 1
		}
		w := rmc.NewWriter()
		w.StructOf(resVer, func(w *rmc.Writer) {
			w.U64(c.PID)
			w.String(u.Name)
			writeClothes(w, u.Clothes)
			w.QBuffer(u.Mii)
			w.U8(u.Language)
			w.String(u.Country)
			w.U8(u.Region)
			w.Bool(commOn)
			w.Bool(tagsOn)
			if resVer >= 1 {
				w.Bool(sp.v1Flag)
			}
		})
		return success(msg, w.Bytes()), true

	case 0x3C: // CanPostCourse -> (bool, u32); a lone u32 desyncs the client
		w := rmc.NewWriter()
		w.Bool(env.smm2Posted(c.PID) < SMM2MaxCourses)
		w.U32(0)
		return success(msg, w.Bytes()), true
	}
	if body, ok := smm2EmptyAnswers[msg.MethodID]; ok {
		return success(msg, body), true
	}
	return nil, false
}

type smm2SyncProfile struct {
	ver        uint8
	user       *smm2User
	hasPrefs   bool
	commentsOn bool
	tagsOn     bool
	syncFlags  uint32
	v1Flag     bool
}

// readSMM2SyncProfile reads v0 or v1 SyncUserProfileParam (verified in SMM2 v3.0.3 @ 0x5f61c0):
// string name, UnknownStruct1 clothes, qBuffer mii, u8 region, string country,
// bool comments_enabled, bool tags_enabled, string device_id, u32 sync_flags, [v1: bool flag].
func readSMM2SyncProfile(r *rmc.Reader) (smm2SyncProfile, error) {
	ver, p, err := r.Struct()
	if err != nil {
		return smm2SyncProfile{}, err
	}
	u := &smm2User{}
	if u.Name, err = p.String(); err != nil {
		return smm2SyncProfile{}, err
	}
	_, cl, err := p.Struct()
	if err != nil {
		return smm2SyncProfile{}, err
	}
	for i := range u.Clothes {
		if u.Clothes[i], err = cl.U16(); err != nil {
			return smm2SyncProfile{}, err
		}
	}
	if u.Mii, err = p.QBuffer(); err != nil {
		return smm2SyncProfile{}, err
	}
	if u.Language, err = p.U8(); err != nil {
		return smm2SyncProfile{}, err
	}
	if u.Country, err = p.String(); err != nil {
		return smm2SyncProfile{}, err
	}
	u.Region = SMM2RegionFromProfile(u.Country, u.Language)
	out := smm2SyncProfile{ver: ver, user: u}
	if commOn, err := p.Bool(); err == nil {
		if tagsOn, err := p.Bool(); err == nil {
			out.hasPrefs = true
			out.commentsOn = commOn
			out.tagsOn = tagsOn
			if _, err := p.String(); err == nil { // pseudo device id
				if flags, err := p.U32(); err == nil {
					out.syncFlags = flags
					if ver >= 1 && p.Remaining() > 0 {
						if f, err := p.Bool(); err == nil {
							out.v1Flag = f
						}
					}
				}
			}
		}
	}
	return out, nil
}

// readSMM2Profile reads RegisterUserParam: name, clothes, Mii, region, country and device id.
func readSMM2Profile(r *rmc.Reader, _ bool) (*smm2User, error) {
	_, p, err := r.Struct()
	if err != nil {
		return nil, err
	}
	u := &smm2User{}
	if u.Name, err = p.String(); err != nil {
		return nil, err
	}
	_, cl, err := p.Struct()
	if err != nil {
		return nil, err
	}
	for i := range u.Clothes {
		if u.Clothes[i], err = cl.U16(); err != nil {
			return nil, err
		}
	}
	if u.Mii, err = p.QBuffer(); err != nil {
		return nil, err
	}
	if u.Language, err = p.U8(); err != nil {
		return nil, err
	}
	if u.Country, err = p.String(); err != nil {
		return nil, err
	}
	u.Region = SMM2RegionFromProfile(u.Country, u.Language)
	if u.Device, err = p.String(); err != nil {
		return nil, err
	}
	return u, nil
}

func writeClothes(w *rmc.Writer, c [4]uint16) {
	w.StructOf(0, func(w *rmc.Writer) {
		for _, v := range c {
			w.U16(v)
		}
	})
}

// u8u32Map writes a Map<u8,u32> holding keys 0..len(values)-1.
func u8u32Map(w *rmc.Writer, values ...uint32) {
	w.List(len(values))
	for k, v := range values {
		w.U8(uint8(k))
		w.U32(v)
	}
}

// writeSMM2UserInfo writes UserInfo version 3 with default/zero stats.
func writeSMM2UserInfo(w *rmc.Writer, pid uint64, u *smm2User, posted uint32) {
	writeSMM2UserInfoWithStats(w, pid, u, SMM2UserStats{
		BattleRank:      1,
		UploadedCourses: posted,
	})
}

// writeSMM2UserInfoWithStats writes UserInfo version 3 populated with live stats.
func writeSMM2UserInfoWithStats(w *rmc.Writer, pid uint64, u *smm2User, st SMM2UserStats) {
	now := nowDateTime()
	lastActive := now
	if !st.LastActive.IsZero() {
		lastActive = switchnex.MakeDateTime(st.LastActive)
	}
	lastUploaded := now
	if !st.LastUploaded.IsZero() {
		lastUploaded = switchnex.MakeDateTime(st.LastUploaded)
	}
	bRank := uint32(st.BattleRank)
	if bRank == 0 {
		bRank = 1
	}
	w.StructOf(3, func(w *rmc.Writer) {
		w.U64(pid)
		if pid == 0 {
			w.String("")
		} else {
			w.String(makerCode(pid))
		}
		w.String(u.Name)
		writeClothes(w, u.Clothes)
		w.QBuffer(u.Mii)
		w.String(u.Country)
		region := u.Region
		if region > 3 {
			region = SMM2RegionFromProfile(u.Country, region)
		}
		w.U8(region)
		w.U64(lastActive)
		w.Bool(true) // unknown; the working server sent true
		w.Bool(u.commentsOn())
		w.Bool(u.tagsOn())
		// play stats: 0 plays, 1 attempts, 2 clears, 3 deaths
		u8u32Map(w, st.Plays, st.Attempts, st.Clears, st.Deaths)
		// maker stats: 0 likes, 1 maker points
		u8u32Map(w, st.LikesReceived, st.MakerPoints)
		// endless high scores per difficulty
		u8u32Map(w, st.EndlessHighScores[0], st.EndlessHighScores[1], st.EndlessHighScores[2], st.EndlessHighScores[3])
		// multiplayer stats, keys 0..14
		u8u32Map(w,
			st.BattleRating,      // 0: versus rating
			bRank,                // 1: versus rank (1=D..6=S+)
			st.VersusPlays,       // 2: versus plays
			st.VersusWins,        // 3: versus wins
			st.VersusLosses,      // 4: versus losses
			st.VersusWinStreak,   // 5: win streak
			st.VersusLoseStreak,  // 6: lose streak
			st.VersusDisconnects, // 7: disconnects
			st.VersusKills,       // 8: kills
			st.VersusKilled,      // 9: killed by others
			st.CoopPlays,         // 10: coop plays
			st.CoopClears,        // 11: coop clears
			0,                    // 12: recent performance
			0,                    // 13
			0,                    // 14
		)
		u8u32Map(w, st.WeeklyMakerPoints)
		w.List(len(st.Badges))
		for _, b := range st.Badges {
			w.StructOf(0, func(bw *rmc.Writer) {
				bw.U16(b.Type)
				bw.U8(b.Rank)
			})
		}
		u8u32Map(w, st.FirstClears, st.WorldRecords)
		u8u32Map(w, st.UploadedCourses, SMM2MaxCourses)
		w.Bool(st.IsOfficial) // v1: official / Nintendo employee
		w.U64(lastUploaded)   // v1: last uploaded
		w.Bool(false)         // v1: unknown
		w.StructOf(0, func(w *rmc.Writer) { // v2: UnknownStruct3
			w.Bool(false)
			w.U64(now)
		})
		w.StringEmptyZero(st.SuperWorldID)   // v3: super world id
		u8u32Map(w, st.UniqueSuperWorldClears) // v3: unique super world clears
		w.Bool(true)                         // v3: unknown; the working server sent true
	})
}

func (e *Env) smm2UserStats(ctx context.Context, pids []uint64) map[uint64]SMM2UserStats {
	full, ok := e.SMM2.(SMM2FullBackend)
	if !ok || len(pids) == 0 {
		return nil
	}
	st, err := full.GetUserStats(ctx, pids)
	if err != nil {
		return nil
	}
	return st
}

// smm2EmptyAnswers are the valid "nothing here" answers for the methods the
// Course World hub and the user screens call, shapes per kinnay's
// datastore_smm2. An NotImplemented on any of them reads as "A communication
// error occurred".
var smm2EmptyAnswers = func() map[uint32][]byte {
	empty := func(build func(w *rmc.Writer)) []byte {
		w := rmc.NewWriter()
		build(w)
		return w.Bytes()
	}
	list := empty(func(w *rmc.Writer) { w.EmptyList() })
	listList := empty(func(w *rmc.Writer) { w.EmptyList(); w.EmptyList() })
	listBool := empty(func(w *rmc.Writer) { w.EmptyList(); w.Bool(true) })
	listListBool := empty(func(w *rmc.Writer) { w.EmptyList(); w.EmptyList(); w.Bool(true) })
	rating := func(w *rmc.Writer) { w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U8(0) }) }
	return map[uint32][]byte{
		0x35: list,         // SearchUsersPlayedCourse
		0x36: list,         // SearchUsersClearedCourse
		0x37: list,         // SearchUsersPositiveRatedCourse
		0x3A: listListBool, // SearchUsersUserPointRanking
		0x3B: nil,          // UpdateLastLoginTime
		0x3F: list,         // GetMiiClothes
		0x40: nil,          // PostActivityQuest
		0x41: {0},          // GetUserNameNgType
		0x46: listList,     // GetCourses
		0x47: listListBool, // SearchCoursesPointRanking
		0x48: listBool,     // SearchCoursesAdvanced
		0x49: listBool,     // SearchCoursesLatest
		0x4A: listBool,     // SearchCoursesPostedBy
		0x4B: list,         // SearchCoursesPositiveRatedBy
		0x4C: list,         // SearchCoursesPlayedBy
		0x4F: list,         // SearchCoursesEndlessMode
		0x50: listBool,     // SearchCoursesFirstClear
		0x51: listBool,     // SearchCoursesBestTime
		0x53: listListBool, // SearchCoursesTermsRanking
		0x54: list,         // SearchCoursesPickUp
		0x55: listList,     // GetCoursesEvent
		0x56: list,         // SearchCoursesEvent
		0x5E: listBool,     // SearchCommentsInOrder
		0x5F: list,         // SearchComments
		0x6C: empty(func(w *rmc.Writer) { // GetEndlessModeStatus
			w.StructOf(0, func(w *rmc.Writer) { w.EmptyList(); w.EmptyList() })
		}),
		0x73: empty(func(w *rmc.Writer) { // GetEndlessModePlayInfo
			// A bare count fails before difficulty selection. Frame the
			// empty per-difficulty collections like GetEndlessModeStatus.
			w.StructOf(0, func(p *rmc.Writer) { p.EmptyList(); p.EmptyList() })
		}),
		0x75: empty(func(w *rmc.Writer) { w.Bool(false); rating(w); rating(w) }), // GetBattleModeRating
		0x99: list,                                                               // GetEventCourseStamp
		0x9A: empty(func(w *rmc.Writer) { // GetEventCourseStatus
			w.StructOf(0, func(w *rmc.Writer) { w.U64(0); w.Bool(false); w.U64(nowDateTime()) })
		}),
		0xA0: listList, // GetWorldMap
		0xA2: list,     // SearchWorldMapPickUp
	}
}()

// getSMM2User looks a maker up in memory, then in the durable store.
func (e *Env) getSMM2User(pid uint64) (*smm2User, bool) {
	if u, ok := e.smm2.get(pid); ok {
		return e.withAccountName(pid, u), true
	}
	if e.SMM2 == nil {
		return nil, false
	}
	ctx, cancel := ctxDB()
	defer cancel()
	u, ok, err := e.SMM2.GetUser(ctx, pid)
	if err != nil || !ok {
		return nil, false
	}
	e.smm2.put(pid, u)
	return e.withAccountName(pid, u), true
}

// withAccountName returns the maker with the account's display name when it is known, else as stored.
// It copies: the stored profile is never rewritten by a read.
func (e *Env) withAccountName(pid uint64, u *smm2User) *smm2User {
	if e.AccountName == nil {
		return u
	}
	if n := e.AccountName(pid); n != "" && n != u.Name {
		c := *u
		c.Name = n
		return &c
	}
	return u
}

// putSMM2User stores a profile in memory and, when there is one, durably.
func (e *Env) putSMM2User(pid uint64, u *smm2User) {
	u = e.withAccountName(pid, u) // the game's own copy of the name never goes ahead of the account's
	e.smm2.put(pid, u)
	if e.SMM2 == nil {
		return
	}
	ctx, cancel := ctxDB()
	defer cancel()
	e.SMM2.PutUser(ctx, pid, u)
}

// smm2Posted is how many courses a maker has published.
func (e *Env) smm2Posted(pid uint64) uint32 {
	if e.SMM2 == nil {
		return 0
	}
	ctx, cancel := ctxDB()
	defer cancel()
	n, err := e.SMM2.CountByOwner(ctx, pid)
	if err != nil {
		return 0
	}
	return uint32(n)
}
