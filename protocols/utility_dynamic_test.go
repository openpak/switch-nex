package protocols

import (
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func TestSMB35IntegerSettingsForPopulation(t *testing.T) {
	low, code := SMB35IntegerSettingsForPopulation(0, 2)
	if code != 0 {
		t.Fatalf("low code=%#x", code)
	}
	if low[0] != 15 || low[1] != 4 || low[2] != 25 || low[3] != 2 || low[4] != 35 || low[5] != 1 {
		t.Fatalf("low schedule = %v", low)
	}

	med, code := SMB35IntegerSettingsForPopulation(0, 8)
	if code != 0 {
		t.Fatalf("med code=%#x", code)
	}
	if med[4] != 50 || med[5] != 2 || med[6] != 60 || med[7] != 1 {
		t.Fatalf("med schedule = %v", med)
	}

	high, code := SMB35IntegerSettingsForPopulation(0, 25)
	if code != 0 {
		t.Fatalf("high code=%#x", code)
	}
	if high[0] != 30 || high[1] != 30 || high[4] != 75 || high[5] != 2 || high[6] != 90 || high[7] != 1 {
		t.Fatalf("high schedule = %v", high)
	}

	// Gameplay tuning keys (10..16) remain identical across tiers.
	for _, m := range []map[uint16]uint32{low, med, high} {
		if len(m) != 17 {
			t.Fatalf("expected 17 keys, got %d", len(m))
		}
		if m[10] != 5 || m[11] != 3 || m[12] != 1 || m[13] != 30 || m[14] != 30 || m[15] != 180 || m[16] != 0 {
			t.Fatalf("unexpected gameplay keys: %v", m)
		}
	}

	// Index 10 (Coin Ranking) and invalid index behave identically at any population.
	idx10, code := SMB35IntegerSettingsForPopulation(10, 1)
	if code != 0 || idx10[0] != SMB35CoinRankingEpoch || idx10[3] != SMB35MaxSingleMatchCoins {
		t.Fatalf("index 10 = (%v, %#x)", idx10, code)
	}
	if _, code := SMB35IntegerSettingsForPopulation(99, 1); code != rmc.ResultInvalidArgument {
		t.Fatalf("unknown index code=%#x, want InvalidArgument", code)
	}
}

func TestTetris99IntegerSettingsForPopulation(t *testing.T) {
	required := []uint16{
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9,
		20, 21, 22, 30, 31, 32, 40, 41, 42, 50,
		60, 61,
		70, 71, 72, 73, 74, 75, 76, 77, 78, 79,
	}
	for _, pop := range []int{0, 1, 4, 5, 15, 16, 50} {
		m, code := Tetris99IntegerSettingsForPopulation(0, pop)
		if code != 0 {
			t.Fatalf("pop=%d code=%#x", pop, code)
		}
		for _, k := range required {
			if _, ok := m[k]; !ok {
				t.Fatalf("pop=%d missing required key %d", pop, k)
			}
		}
		if m[9] != 1 || m[61] != 1 {
			t.Fatalf("pop=%d min_players public=%d private=%d, want 1", pop, m[9], m[61])
		}
		// Timers in (0,2,4,6,8) must be strictly increasing.
		for k := uint16(0); k < 8; k += 2 {
			if m[k] >= m[k+2] {
				t.Fatalf("pop=%d timers not ascending: key[%d]=%d >= key[%d]=%d", pop, k, m[k], k+2, m[k+2])
			}
		}
	}
	low, _ := Tetris99IntegerSettingsForPopulation(0, 2)
	med, _ := Tetris99IntegerSettingsForPopulation(0, 10)
	high, _ := Tetris99IntegerSettingsForPopulation(0, 30)
	if !(low[8] < med[8] && med[8] < high[8]) {
		t.Fatalf("expected low < med < high max wait: %d / %d / %d", low[8], med[8], high[8])
	}
}

func TestPacMan99IntegerSettingsForPopulation(t *testing.T) {
	required := []uint16{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 20, 21}
	for _, pop := range []int{0, 2, 4, 5, 15, 16, 50} {
		m, code := PacMan99IntegerSettingsForPopulation(0, pop)
		if code != 0 {
			t.Fatalf("pop=%d code=%#x", pop, code)
		}
		for _, k := range required {
			if _, ok := m[k]; !ok {
				t.Fatalf("pop=%d missing key %d", pop, k)
			}
		}
		if m[9] < 2 || m[21] < 2 {
			t.Fatalf("pop=%d min_players dropped below 2: public=%d private=%d", pop, m[9], m[21])
		}
		for k := uint16(0); k < 8; k += 2 {
			if m[k] >= m[k+2] {
				t.Fatalf("pop=%d timers not ascending: key[%d]=%d >= key[%d]=%d", pop, k, m[k], k+2, m[k+2])
			}
		}
	}
	low, _ := PacMan99IntegerSettingsForPopulation(0, 2)
	med, _ := PacMan99IntegerSettingsForPopulation(0, 10)
	high, _ := PacMan99IntegerSettingsForPopulation(0, 30)
	if !(low[8] < med[8] && med[8] < high[8]) {
		t.Fatalf("expected low < med < high max wait: %d / %d / %d", low[8], med[8], high[8])
	}
}

func TestSMM2IntegerSettingsForPopulation(t *testing.T) {
	low, _ := SMM2IntegerSettingsForPopulation(0, 2)
	med, _ := SMM2IntegerSettingsForPopulation(0, 8)
	high, _ := SMM2IntegerSettingsForPopulation(0, 20)
	if low[9] != 25 || med[9] != 40 || high[9] != 60 {
		t.Fatalf("SMM2 key 9 = (%d, %d, %d), want (25, 40, 60)", low[9], med[9], high[9])
	}
	// Non-timer keys remain identical across tiers.
	for k, v := range high {
		if k == 9 {
			continue
		}
		if low[k] != v || med[k] != v {
			t.Fatalf("SMM2 key %d differed: low=%d med=%d high=%d", k, low[k], med[k], v)
		}
	}
}

func TestOnlinePlayersOverride(t *testing.T) {
	env := NewEnv("super-mario-bros-35", "127.0.0.1", 22160)
	if got := env.OnlinePlayers(); got != 0 {
		t.Fatalf("unbound OnlinePlayers() = %d, want 0", got)
	}
	env.OnlinePlayersOverride = func() int { return 7 }
	if got := env.OnlinePlayers(); got != 7 {
		t.Fatalf("override OnlinePlayers() = %d, want 7", got)
	}
}
