package mk8dstore

import "testing"

func TestTournamentIsTeam(t *testing.T) {
	solo := defaultMK8DAttributes()
	team := append([]int64(nil), solo...)
	team[3] = 2

	vehiclesOnly := append([]int64(nil), solo...)
	vehiclesOnly[4] = 2

	cases := []struct {
		name string
		in   tournament
		want bool
	}{
		{"empty", tournament{}, false},
		{"default solo", tournament{Attributes: solo}, false},
		{"attr4 vehicles not team", tournament{Attributes: vehiclesOnly}, false},
		{"attr3 team", tournament{Attributes: team}, true},
		{"red team label", tournament{Attributes: solo, RedTeam: "Fire"}, true},
		{"blue team label", tournament{Attributes: solo, BlueTeam: "Snow"}, true},
	}
	for _, tc := range cases {
		if got := tc.in.isTeam(); got != tc.want {
			t.Errorf("%s: isTeam() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
