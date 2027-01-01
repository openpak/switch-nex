package protocols

import (
	"context"
	"fmt"
	"time"
)

// SMM2MaxCourses is the 100-course upload slot cap of SMM2 2.0+ / 3.0.3.
const SMM2MaxCourses = 100

// SMM2UserStats aggregates a maker's live statistics for UserInfo (method 48)
// and leaderboards (methods 50-58).
type SMM2UserStats struct {
	Plays                  uint32
	Attempts               uint32
	Clears                 uint32
	Deaths                 uint32
	LikesReceived          uint32
	MakerPoints            uint32
	WeeklyMakerPoints      uint32
	EndlessHighScores      [4]uint32
	BattleRating           uint32
	BattleRank             uint8 // 1=D, 2=C, 3=B, 4=A, 5=S, 6=S+
	VersusPlays            uint32
	VersusWins             uint32
	VersusLosses           uint32
	VersusWinStreak        uint32
	VersusLoseStreak       uint32
	VersusDisconnects      uint32
	VersusKills            uint32
	VersusKilled           uint32
	CoopPlays              uint32
	CoopClears             uint32
	FirstClears            uint32
	WorldRecords           uint32
	UploadedCourses        uint32
	LastUploaded           time.Time
	LastActive             time.Time
	IsOfficial             bool
	SuperWorldID           string
	UniqueSuperWorldClears uint32
	Badges                 []SMM2Badge
}

// SMM2Badge is one profile medal/ribbon displayed on a maker card.
// Type: 0=MakerPoints, 1-4=Endless Easy..SuperExpert, 5=Versus, 6=Clears, 7=FirstClears, 8=WRs, 9=WeeklyMakerPoints.
// Rank: 1=GoldRibbon, 2=SilverRibbon, 3=BronzeRibbon, 4=Gold, 5=Silver, 6=Bronze.
type SMM2Badge struct {
	Type uint16
	Rank uint8
}

// SMM2MiiClothes is one unlocked Mii outfit entry (methods 62/63).
// Wire order verified in SMM2 v3.0.3 @ 0x14d8360 / 0x172e1b0: (category, itemNumber, isNew).
type SMM2MiiClothes struct {
	Category uint16 // 0..3 (Headwear, Tops/Full-body, Bottoms, Category 3)
	ItemID   uint16 // 0..99 (number in MiiClothesDataList.byml)
	IsNew    bool
}

// SMM2DeathPosition is one death marker on a course (methods 96/103).
type SMM2DeathPosition struct {
	Course     uint64
	X          uint16
	Y          uint16
	IsSubworld bool
}

// SMM2EndlessPlayEntry is one cleared course node in an Endless Challenge run
// (GetEndlessModePlayInfo, method 115, verified in SMM2 v3.0.3 @ 0x5ec1b0 / 0x1521760).
type SMM2EndlessPlayEntry struct {
	CourseID    uint64 `json:"course_id"`
	Status      uint8  `json:"status"`       // 0=cleared (verified in v3.0.3 @ 0x1521760)
	CourseIndex uint32 `json:"course_index"` // 1-based clear number ((courseIndex - 1) % 32 on the map)
	Style       uint8  `json:"style"`
	Theme       uint8  `json:"theme"`
}

// SMM2EndlessRun is one durable Endless Challenge run per (player, difficulty).
// State matches SMM2 v3.0.3 GetEndlessModeStatus (0x14ec2d0 / 0x1a26850):
// 0=idle/none, 1=playing (in-course), 2=suspended (resumable), 3=finished.
type SMM2EndlessRun struct {
	Difficulty    uint8
	Lives         uint8
	Score         uint32
	Coins         uint8
	Points        uint32
	ActiveCourse  uint64
	State         uint8 // 0=idle/none, 1=playing, 2=suspended, 3=finished
	PlayedCourses []uint64
	PlayHistory   []SMM2EndlessPlayEntry
	Started       time.Time
	Updated       time.Time
}

// SMM2EndlessStatus is a player's full Endless Challenge state across all four difficulties.
type SMM2EndlessStatus struct {
	Runs       [4]SMM2EndlessRun
	HighScores [4]uint32
}

// SMM2BattleOutcome values reported in EndBattleModeParam.battleResults (method 119),
// verified against SMM2 v3.0.3 exefs/main (0x1437770, 0x1504a54, 0x1587ad0).
const (
	SMM2BattleOutcomeLose         uint8 = 0 // lost (did not reach goal)
	SMM2BattleOutcomeWin          uint8 = 1 // won (1st to reach goal)
	SMM2BattleOutcomeDraw         uint8 = 3 // draw / time up
	SMM2BattleOutcomeDisconnect   uint8 = 5 // disconnected / unfinished
	SMM2BattleOutcomeQuit         uint8 = 6 // non-participant / quit
	SMM2BattleOutcomeGoalAfterWin uint8 = 7 // reached goal after winner (reduced loss)
)

// SMM2MaxBattleRating is the maximum Versus rating accepted by the SMM2 v3.0.3
// post-match display (0x1bf0edc caps prev/cur at 0x1f40 = 8000).
const SMM2MaxBattleRating uint32 = 8000

// SMM2BattleRating is a player's Multiplayer Versus rating and rank (methods 117/119).
type SMM2BattleRating struct {
	Rating uint32
	Rank   uint8 // 1=D..6=S+
}

// SMM2BattleEndInput carries the EndBattleMode (119) report.
type SMM2BattleEndInput struct {
	Results          map[uint64]uint8 // pid -> SMM2BattleOutcome (0=lose, 1=win, 3=draw, 5=disconnect, 6=quit, 7=goal-after-winner)
	KillCount        uint32
	KilledCount      uint32
	GlickoRate       uint32
	GlickoDeviation  uint32
	GlickoVolatility uint32
}

// SMM2WorldMap is a published Super World (methods 159-166).
type SMM2WorldMap struct {
	ID            string
	Owner         uint64
	MapData       []byte
	CourseIDs     []uint64
	ThumbnailID   string
	ThumbnailSize uint32
	Worlds        uint8
	Levels        uint8
	PlanetType    uint8
	Unk5          uint32
	NinjiCounts   map[uint8]uint32
	Created       time.Time
	Updated       time.Time
}

// SMM2WorldProgress is one player's saved progress inside a Super World (methods 163/165/166).
type SMM2WorldProgress struct {
	WorldID      string
	Player       uint64
	U64_1        uint64
	U64_2        uint64
	B1           uint8
	B2           uint8
	B3           uint8
	B4           uint8
	B5           uint8
	B6           uint8
	U32_1        uint32
	U32_2        uint32
	ProgressData []byte
	Cleared      bool
	Updated      time.Time
}

// SMM2EventCourse is a Ninji Speedrun / Event Course (methods 85-87, 102, 153-158, 169).
type SMM2EventCourse struct {
	DataID         uint64
	Name           string
	Description    string
	Style          uint8
	Theme          uint8
	ClearCondition uint32
	ClearMagnitude uint16
	BodySize       uint32
	OneScreenSize  uint32
	EntireSize     uint32
	MedalGoldMS    uint32
	MedalSilverMS  uint32
	MedalBronzeMS  uint32
	StartTime      time.Time
	EndTime        time.Time
	Active         bool
	Plays          uint32
	Clears         uint32
	PersonalBestMS uint32
	PersonalGhost  string
	GhostSize      uint32
}

// SMM2EventGhost is one recorded ghost replay for a Ninji Speedrun (methods 157/169).
type SMM2EventGhost struct {
	Player  uint64
	TimeMS  uint32
	GhostID string
	Size    uint32
}

// SMM2EventHistogram is the clear-time distribution for a Ninji Speedrun (method 156).
type SMM2EventHistogram struct {
	Course        uint64
	StartMS       uint32
	EndMS         uint32
	StepMS        uint32
	Bins          []uint32
	MedalGoldMS   uint32
	MedalSilverMS uint32
	MedalBronzeMS uint32
	TotalPlayers  uint32
}

// SMM2Notification is one Course World notification item (methods 125-129).
type SMM2Notification struct {
	ID        string
	Recipient uint64
	Actor     uint64
	Course    uint64
	Kind      uint8 // 0=like, 1=comment, 2=first_clear, 3=world_record, 4=follow, 5=ng_course
	Message   string
	IsRead    bool
	Created   time.Time
}

// SMM2Report is an in-game moderation report (methods 139-142).
type SMM2Report struct {
	Reporter   uint64
	TargetKind uint8 // 0=course, 1=comment, 2=user, 3=bug
	TargetID   string
	Reason     uint8
	Detail     string
}

// SMM2UserRankEntry is one ranked maker on a leaderboard (methods 50-52, 57-58).
type SMM2UserRankEntry struct {
	PID  uint64
	Rank uint32
}

// SMM2ResultOutcome describes whether a recorded clear earned a first clear or new world record.
type SMM2ResultOutcome struct {
	Recorded      bool
	CourseOwner   uint64
	IsFirstClear  bool
	IsWorldRecord bool
}

// SMM2WorldThumbnailKey is the S3 key of a Super World thumbnail.
func SMM2WorldThumbnailKey(id string) string { return fmt.Sprintf("world/%s", id) }

// SMM2EventBodyKey is the S3 key of an Event / Ninji course body.
func SMM2EventBodyKey(id uint64) string { return fmt.Sprintf("event/%d/course.bcd", id) }

// SMM2EventThumbKey is the S3 key of an Event / Ninji course thumbnail (1=one_screen, 2=entire).
func SMM2EventThumbKey(id uint64, typ uint8) string {
	return fmt.Sprintf("event/%d/thumb_%d.jpg", id, typ)
}

// SMM2EventGhostKey is the S3 key of a Ninji ghost replay.
func SMM2EventGhostKey(course uint64, ghostID string) string {
	return fmt.Sprintf("event/%d/ghost/%s", course, ghostID)
}

// SMM2BattleRankForRating maps Versus rating points to SMM2 rank (1=D..6=S+).
func SMM2BattleRankForRating(rating uint32) uint8 {
	switch {
	case rating >= 5000:
		return 6 // S+
	case rating >= 4000:
		return 5 // S
	case rating >= 3000:
		return 4 // A
	case rating >= 2000:
		return 3 // B
	case rating >= 1000:
		return 2 // C
	default:
		return 1 // D
	}
}

// SMM2FullBackend extends SMM2Backend with durable storage for all remaining
// Super Mario Maker 2 features (user stats, leaderboards, social, tags, deaths,
// Mii clothes, persistent Endless runs, Multiplayer Versus/Co-op, Super Worlds,
// Ninji Speedruns/Events, notifications, and reporting).
// *smm2store.Store implements both SMM2Backend and SMM2FullBackend.
type SMM2FullBackend interface {
	SMM2Backend

	// User stats, sync flags, clothes, social & rankings
	GetUserStats(ctx context.Context, pids []uint64) (map[uint64]SMM2UserStats, error)
	UpdateUserPrefs(ctx context.Context, pid uint64, commentsEnabled, tagsEnabled bool) error
	GetMiiClothes(ctx context.Context, pid uint64) ([]SMM2MiiClothes, error)
	UpdateMiiClothes(ctx context.Context, pid uint64, items []SMM2MiiClothes) error
	ListFollowees(ctx context.Context, follower uint64, offset, limit int) ([]uint64, bool, error)
	ListOfficialUsers(ctx context.Context, offset, limit int) ([]uint64, bool, error)
	ListCourseUsers(ctx context.Context, course uint64, kind string, limit int) ([]uint64, error) // "played"|"cleared"|"liked"
	RankUsers(ctx context.Context, board string, difficulty uint8, rejectRegions []uint8, offset, limit int) ([]SMM2UserRankEntry, bool, error)

	// Course tags, battle/coop counts, deaths, detailed search outcome
	UpdateCourseTags(ctx context.Context, caller, dataID uint64, tag1, tag2 uint8) (bool, error)
	RecordResultDetailed(ctx context.Context, r SMM2Result) (SMM2ResultOutcome, error)
	RecordDeath(ctx context.Context, d SMM2DeathPosition) error
	GetDeaths(ctx context.Context, course uint64, limit int) ([]SMM2DeathPosition, error)
	RecordMultiplayerCoursePlay(ctx context.Context, course, player uint64, isCoop, cleared bool) error

	// Persistent ranked Endless Challenge
	GetEndlessStatus(ctx context.Context, pid uint64) (SMM2EndlessStatus, error)
	InitEndless(ctx context.Context, pid uint64, difficulty uint8) (SMM2EndlessRun, error)
	StartEndlessCourse(ctx context.Context, pid uint64, difficulty uint8, course uint64) (SMM2EndlessRun, error)
	DominateEndlessCourse(ctx context.Context, pid uint64, difficulty uint8, course uint64, livesEarned, coins uint8, points uint32, style, theme uint8) (SMM2EndlessRun, error)
	PassEndlessCourse(ctx context.Context, pid uint64, difficulty uint8, course uint64) (SMM2EndlessRun, error)
	SuspendEndless(ctx context.Context, pid uint64, difficulty uint8) error
	FinishEndless(ctx context.Context, pid uint64, difficulty uint8) error
	GetEndlessRank(ctx context.Context, pid uint64, difficulty uint8) (uint32, error)

	// Multiplayer Versus & Co-op
	GetBattleRating(ctx context.Context, pid uint64) (prev, cur SMM2BattleRating, penaltyApplied bool, err error)
	StartBattle(ctx context.Context, pid, course uint64, gid uint32, isCoop bool) error
	EndBattle(ctx context.Context, pid uint64, in SMM2BattleEndInput) (prev, cur SMM2BattleRating, won bool, err error)
	ForceEndBattle(ctx context.Context, pid uint64) error
	EndCoop(ctx context.Context, pid, course uint64, cleared bool) error

	// Notifications & reports
	AddNotification(ctx context.Context, n SMM2Notification) error
	HasUnreadNotifications(ctx context.Context, pid uint64) (hasNotif, hasNews, hasEvent bool, err error)
	AckNewNotifications(ctx context.Context, pid uint64, mask uint32) error
	ListNotifications(ctx context.Context, pid uint64, limit int) ([]SMM2Notification, error)
	MarkNotificationsRead(ctx context.Context, pid uint64, ids []string) error
	ListNgCourseNotifications(ctx context.Context, pid uint64) ([]SMM2Notification, error)
	CreateReport(ctx context.Context, rep SMM2Report) error

	// Super Worlds
	RegisterWorldMap(ctx context.Context, wm SMM2WorldMap) (string, error)
	GetWorldMaps(ctx context.Context, ids []string) (map[string]SMM2WorldMap, error)
	SearchWorldMapsPlayedBy(ctx context.Context, pid uint64, offset, limit int) ([]SMM2WorldMap, error)
	SearchWorldMapsPickUp(ctx context.Context, excludeOwner uint64, limit int) ([]SMM2WorldMap, error)
	DeleteWorldMap(ctx context.Context, owner uint64) (bool, error)
	GetWorldProgress(ctx context.Context, pid uint64, worldID string) (SMM2WorldProgress, bool, error)
	InitWorldProgress(ctx context.Context, pid uint64, worldID string, lives uint32) error
	UpdateWorldProgress(ctx context.Context, p SMM2WorldProgress) (newlyCleared bool, err error)

	// Event Courses / Ninji Speedruns
	ListEventCourses(ctx context.Context, pid uint64, ids []uint64) ([]SMM2EventCourse, error)
	RecordEventResult(ctx context.Context, pid, course uint64, clearMS uint32, ghostID string, ghostSize uint32) (newlyCleared bool, err error)
	GetEventStamps(ctx context.Context, pid uint64) (uint32, error)
	MarkEventRead(ctx context.Context, pid uint64, course uint64) error
	GetEventHistogram(ctx context.Context, course uint64) (SMM2EventHistogram, error)
	GetEventGhosts(ctx context.Context, course uint64, approxMS uint32, limit int, onlyPIDs []uint64) ([]SMM2EventGhost, error)
}
