package duels

import "fmt"

// WinnerLogin mirrors winnerLogin(run).
func WinnerLogin(run *DuelRun) string {
	if run == nil {
		return ""
	}
	if run.Winner == "left" {
		return run.Challenger
	}
	return run.Opponent
}

// LoserLogin mirrors loserLogin(run).
func LoserLogin(run *DuelRun) string {
	if run == nil {
		return ""
	}
	if run.Winner == "left" {
		return run.Opponent
	}
	return run.Challenger
}

// RemainingHp mirrors remainingHp(turns, side, maxHp = MAX_HP).
func RemainingHp(turns []DuelTurn, side string, maxHp int64) int64 {
	hp := maxHp
	for _, turn := range turns {
		if turn.Attacker == side {
			hp += turn.Heal
			if hp > maxHp {
				hp = maxHp
			}
			continue
		}
		hp -= turn.Damage
		if hp < 0 {
			hp = 0
		}
		hp += turn.ComboHeal
		if hp > maxHp {
			hp = maxHp
		}
	}
	return hp
}

// WinnerMessage mirrors winnerMessage(run) exactly, including Spanish and
// upset wording. All strings are native UTF-8.
func WinnerMessage(run *DuelRun) string {
	if run == nil {
		return ""
	}
	var hp *int64
	if len(run.Turns) > 0 {
		maxHp := int64(MaxHpDefault)
		if run.MaxHp != nil {
			maxHp = *run.MaxHp
		}
		value := RemainingHp(run.Turns, run.Winner, maxHp)
		hp = &value
	}
	upset := run.Enraged != "" && run.Enraged != run.Winner
	winner := WinnerLogin(run)
	loser := LoserLogin(run)

	if upset {
		remaining := ""
		if hp != nil {
			if run.Language == "es" {
				remaining = fmt.Sprintf(" con %d HP restantes", *hp)
			} else {
				remaining = fmt.Sprintf(" with %d HP left", *hp)
			}
		}
		if run.Language == "es" {
			return fmt.Sprintf("¡IMPOSIBLE! @%s ha derrotado al streamer enfurecido @%s%s!", winner, loser, remaining)
		}
		return fmt.Sprintf("UNBELIEVABLE! @%s has defeated the enraged streamer @%s%s!", winner, loser, remaining)
	}
	if run.Language == "es" {
		if hp == nil {
			return fmt.Sprintf("@%s ha ganado el duelo contra @%s.", winner, loser)
		}
		return fmt.Sprintf("@%s ha ganado el duelo contra @%s con %d HP restantes.", winner, loser, *hp)
	}
	if hp == nil {
		return fmt.Sprintf("@%s has won the duel against @%s.", winner, loser)
	}
	return fmt.Sprintf("@%s has won the duel against @%s with %d HP left.", winner, loser, *hp)
}

// NextDeadline mirrors nextDeadline(run): the next phrase time or endsAt.
func NextDeadline(run *DuelRun) int64 {
	if run == nil {
		return 0
	}
	if run.PhraseIndex >= 0 && run.PhraseIndex < int64(len(run.Phrases)) {
		return run.Phrases[run.PhraseIndex].At
	}
	return run.EndsAt
}
