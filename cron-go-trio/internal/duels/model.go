// Package duels settles accepted battles. The bot already simulated the
// fight and saved its turns, settings and chat timeline at acceptance.
package duels

import "fmt"

type battle struct {
	ID                    string   `bson:"id"`
	Challenger            string   `bson:"challenger"`
	Opponent              string   `bson:"opponent"`
	Winner                string   `bson:"winner"`
	Mode                  string   `bson:"mode"`
	Enraged               string   `bson:"enraged"`
	Language              string   `bson:"language"`
	MaxHP                 int      `bson:"maxHp"`
	Turns                 []turn   `bson:"turns"`
	EndsAt                float64  `bson:"endsAt"`
	CompletedAt           *float64 `bson:"completedAt"`
	Tracked               *bool    `bson:"tracked"`
	TimeoutEnabled        bool     `bson:"timeoutEnabled"`
	TimeoutSeconds        int      `bson:"timeoutSeconds"`
	TimeoutAttempted      bool     `bson:"timeoutAttempted"`
	AnnouncementAttempted bool     `bson:"announcementAttempted"`
	Phrases               []phrase `bson:"phrases"`
	PhraseIndex           int      `bson:"phraseIndex"`
}

type turn struct {
	Attacker  string `bson:"attacker"`
	Heal      int    `bson:"heal"`
	ComboHeal int    `bson:"comboHeal"`
	Damage    int    `bson:"damage"`
}

type phrase struct {
	At   float64 `bson:"at"`
	Text string  `bson:"text"`
}

func (b *battle) players() (string, string) {
	if b.Winner == "left" {
		return b.Challenger, b.Opponent
	}
	return b.Opponent, b.Challenger
}

func (b *battle) upset() bool { return b.Enraged != "" && b.Enraged != b.Winner }
func (b *battle) tracks() bool {
	if b.Tracked != nil {
		return *b.Tracked
	}
	return b.Mode == "overlay"
}

func (b *battle) remainingHP() int {
	limit := b.MaxHP
	if limit == 0 {
		limit = 100
	}
	hp := limit
	for _, t := range b.Turns {
		if t.Attacker == b.Winner {
			hp = min(limit, hp+t.Heal)
		} else {
			hp = min(limit, max(0, hp-t.Damage)+t.ComboHeal)
		}
	}
	return hp
}

func (b *battle) message() string {
	w, l := b.players()
	remaining := ""
	if len(b.Turns) > 0 {
		if b.Language == "es" {
			remaining = fmt.Sprintf(" con %d HP restantes", b.remainingHP())
		} else {
			remaining = fmt.Sprintf(" with %d HP left", b.remainingHP())
		}
	}
	if b.Language == "es" {
		if b.upset() {
			return "¡IMPOSIBLE! @" + w + " ha derrotado al streamer enfurecido @" + l + remaining + "!"
		}
		return "@" + w + " ha ganado el duelo contra @" + l + remaining + "."
	}
	if b.upset() {
		return "UNBELIEVABLE! @" + w + " has defeated the enraged streamer @" + l + remaining + "!"
	}
	return "@" + w + " has won the duel against @" + l + remaining + "."
}
