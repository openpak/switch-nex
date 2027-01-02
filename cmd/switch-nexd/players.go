package main

import (
	"context"
	"log"
	"time"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
	"google.golang.org/grpc/status"
)

// Use the serving endpoint's catalogue ID, never a game ID supplied by the
// client. Where multiple editions share one endpoint this is the primary ID.
var playerTitles = map[string]string{
	"animal-crossing-new-horizons":      "01006f8002326000",
	"arms":                              "01009b500007c000",
	"astroneer":                         "0100e63013e60000",
	"castle-crashers-remastered":        "010001300d14a000",
	"clubhouse-games-51":                "010047700d540000",
	"dont-starve-together":              "010090100e334000",
	"duck-game":                         "0100750001c70000",
	"full-metal-furies":                 "010079300ad54000",
	"gang-beasts":                       "0100d58012e12000",
	"grounded":                          "01006f301ae9c000",
	"heroes-of-hammerwatch":             "0100d2b00bc54000",
	"kirbys-dream-buffet":               "0100a8e016236000",
	"lethal-league-blaze":               "01003ab00983c000",
	"luigis-mansion-3":                  "0100dca0064a6000",
	"mario-golf-super-rush":             "0100c9c00e25c000",
	"mario-kart-8-deluxe":               "0100152000022000",
	"mario-party-superstars":            "01006fe013472000",
	"mario-strikers-battle-league":      "010019401051c000",
	"mario-tennis-aces":                 "0100bde00862a000",
	"minecraft":                         "01006bd001e06000",
	"minecraft-legends":                 "01007c6012cc8000",
	"monopoly":                          "01007430037f6000",
	"nidhogg-2":                         "0100c8700b0b6000",
	"nobody-saves-the-world":            "0100787014460000",
	"pac-man-99":                        "0100ad9012510000",
	"pico-park":                         "01004ea00df70000",
	"risk-of-rain":                      "0100aaa00acbe800",
	"risk-of-rain-2":                    "010076d00e4ba000",
	"risk-of-rain-returns":              "0100d1801a0f4000",
	"rivals-of-aether":                  "0100d2700de7c000",
	"speedrunners":                      "0100c8b00c4ae000",
	"splatoon-2":                        "01003bc0000a0000",
	"streets-of-rage-4":                 "0100ec9010258000",
	"super-mario-3d-world-bowsers-fury": "010028600ebda000",
	"super-mario-bros-35":               "0100277011f1a000",
	"super-mario-maker-2":               "01009b90006dc000",
	"super-mario-odyssey":               "0100000000010000",
	"super-smash-bros-ultimate":         "01006a800016e000",
	"tetris-99":                         "010040600c5ce000",
	"tmnt-shredders-revenge":            "0100fe701475a000",
}

// The secure connection spans races, room changes and matchmaking. Report
// only proved accounts, independent of whether the client publishes presence.
func (s *service) onlinePlayers() []*accountv1.OnlinePlayer {
	title := playerTitles[s.env.Name]
	if title == "" {
		return nil
	}
	var players []*accountv1.OnlinePlayer
	seen := map[string]bool{}
	for _, pid := range s.secure.ConnectedTicketPIDs() {
		value, _ := s.ids.members.Load(pid)
		who, _ := value.(member)
		if who.AccountID == "" || seen[who.AccountID] {
			continue
		}
		seen[who.AccountID] = true
		players = append(players, &accountv1.OnlinePlayer{AccountId: who.AccountID, Namespace: "switch", TitleId: title})
	}
	return players
}

func (s *service) reportPlayers(client accountv1.SessionsClient) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for range tick.C {
		players := s.onlinePlayers()
		for len(players) > 0 {
			n := min(len(players), 1000)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			_, err := client.MarkOnline(ctx, &accountv1.MarkOnlineRequest{Players: players[:n]})
			cancel()
			if err != nil {
				log.Printf("[%s] player count report: %s", s.env.Name, status.Code(err))
				break
			}
			players = players[n:]
		}
	}
}
