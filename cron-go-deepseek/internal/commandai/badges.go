package commandai

import "strings"

type FormattedBadges struct {
	FormattedBadges string
	BadgeList       []string
	IsMod           bool
	IsSub           bool
	SubMonths       int
}

func parseBadgeInfoMonths(info string) int {
	text := strings.TrimLeft(info, " \t\r\n\f\v\uFEFF")
	sign := 1
	if strings.HasPrefix(text, "-") {
		sign = -1
		text = text[1:]
	} else if strings.HasPrefix(text, "+") {
		text = text[1:]
	}
	end := 0
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	value := 0
	for i := 0; i < end; i++ {
		value = value*10 + int(text[i]-'0')
		if value > 1_000_000_000 {
			return 0
		}
	}
	return sign * value
}

func formatBadges(badges []Badge) FormattedBadges {
	if len(badges) == 0 {
		return FormattedBadges{BadgeList: []string{}}
	}
	findBadge := func(setID string) *Badge {
		for i := range badges {
			if badges[i].SetID == setID {
				return &badges[i]
			}
		}
		return nil
	}
	labels := make([]string, 0)
	isMod := false
	isSub := false
	subMonths := 0

	if findBadge("broadcaster") != nil {
		labels = append(labels, "[STREAMER]")
		isMod = true
	} else if findBadge("moderator") != nil {
		labels = append(labels, "[MOD]")
		isMod = true
	} else if findBadge("vip") != nil {
		labels = append(labels, "[VIP]")
	}
	if founder := findBadge("founder"); founder != nil {
		subMonths = parseBadgeInfoMonths(founder.Info)
		labels = append(labels, "[FOUNDER "+jsString(subMonths)+"M]")
		isSub = true
	} else if subscriber := findBadge("subscriber"); subscriber != nil {
		subMonths = parseBadgeInfoMonths(subscriber.Info)
		labels = append(labels, "[SUB "+jsString(subMonths)+"M]")
		isSub = true
	}
	if findBadge("premium") != nil {
		labels = append(labels, "[PRIME]")
	}
	if findBadge("partner") != nil {
		labels = append(labels, "[PARTNER]")
	}
	if findBadge("staff") != nil {
		labels = append(labels, "[STAFF]")
	}
	if findBadge("turbo") != nil {
		labels = append(labels, "[TURBO]")
	}
	if findBadge("sub-gifter") != nil {
		labels = append(labels, "[SUB-GIFTER]")
	}
	formatted := ""
	if len(labels) > 0 {
		formatted = strings.Join(labels, " ") + " "
	}
	return FormattedBadges{
		FormattedBadges: formatted,
		BadgeList:       labels,
		IsMod:           isMod,
		IsSub:           isSub,
		SubMonths:       subMonths,
	}
}
