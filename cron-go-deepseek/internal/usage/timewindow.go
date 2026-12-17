package usage

import (
	"context"
	"regexp"
	"sort"
	"time"
	_ "time/tzdata"

	"dimacron/internal/wire"
)

var dateLabelPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// ResolveWindowInput mirrors resolveAiUsageWindow input.
type ResolveWindowInput struct {
	From     string
	To       string
	TimeZone string
	Now      *time.Time
	MaxDays  int
}

// ResolvePeriodInput mirrors resolveAiUsagePeriod input.
type ResolvePeriodInput struct {
	CustomerID       string
	FreePeriodAnchor *time.Time
	From             string
	To               string
	TimeZone         string
	Now              *time.Time
	MaxDays          int
	GetCustomerState PolarCustomerStateGetter
}

// DateRange is a half-open [Start, End) period.
type DateRange struct {
	Start time.Time
	End   time.Time
}

func loadTimeZone(value string) (*time.Location, string, error) {
	trimmed := wire.TrimSpace(value)
	if trimmed == "" {
		trimmed = "UTC"
	}
	location, err := time.LoadLocation(trimmed)
	if err != nil {
		return nil, "", validationError("Invalid timezone")
	}
	return location, trimmed, nil
}

func formatLocalDate(date time.Time, location *time.Location) string {
	return date.In(location).Format("2006-01-02")
}

type dateLabel struct {
	year, month, day int
}

func parseDateLabel(value, field string) (dateLabel, error) {
	if !dateLabelPattern.MatchString(value) {
		return dateLabel{}, validationError(field + " must use YYYY-MM-DD")
	}
	var labelled dateLabel
	if _, err := fmtSscanfDate(value, &labelled); err != nil {
		return dateLabel{}, validationError(field + " must use YYYY-MM-DD")
	}
	candidate := time.Date(labelled.year, time.Month(labelled.month), labelled.day, 0, 0, 0, 0, time.UTC)
	if candidate.Year() != labelled.year || int(candidate.Month()) != labelled.month || candidate.Day() != labelled.day {
		return dateLabel{}, validationError(field + " is not a valid date")
	}
	return labelled, nil
}

func fmtSscanfDate(value string, out *dateLabel) (int, error) {
	// Parse manually to keep the exact YYYY-MM-DD validation.
	var y, m, d int
	for i := 0; i < len(value); i++ {
		if i == 4 || i == 7 {
			if value[i] != '-' {
				return 0, validationError("date format")
			}
			continue
		}
		if value[i] < '0' || value[i] > '9' {
			return 0, validationError("date format")
		}
	}
	y = (int(value[0]-'0') * 1000) + (int(value[1]-'0') * 100) + (int(value[2]-'0') * 10) + int(value[3]-'0')
	m = (int(value[5]-'0') * 10) + int(value[6]-'0')
	d = (int(value[8]-'0') * 10) + int(value[9]-'0')
	out.year, out.month, out.day = y, m, d
	return 3, nil
}

func shiftDateLabel(value string, days int) (string, error) {
	parsed, err := parseDateLabel(value, "date")
	if err != nil {
		return "", err
	}
	shifted := time.Date(parsed.year, time.Month(parsed.month), parsed.day+days, 0, 0, 0, 0, time.UTC)
	return shifted.Format("2006-01-02"), nil
}

func shiftDateLabelNoErr(value string, days int) string {
	parsed, err := parseDateLabel(value, "date")
	if err != nil {
		return value
	}
	shifted := time.Date(parsed.year, time.Month(parsed.month), parsed.day+days, 0, 0, 0, 0, time.UTC)
	return shifted.Format("2006-01-02")
}

func zonedStartOfDay(value string, location *time.Location) (time.Time, error) {
	parsed, err := parseDateLabel(value, "date")
	if err != nil {
		return time.Time{}, err
	}
	wallClockUTC := time.Date(parsed.year, time.Month(parsed.month), parsed.day, 0, 0, 0, 0, time.UTC)
	guess := wallClockUTC
	for iteration := 0; iteration < 3; iteration++ {
		inZone := guess.In(location)
		representedUTC := time.Date(
			inZone.Year(), inZone.Month(), inZone.Day(),
			inZone.Hour(), inZone.Minute(), inZone.Second(), 0, time.UTC,
		)
		delta := representedUTC.Sub(guess)
		next := wallClockUTC.Add(-delta)
		if next.Equal(guess) {
			break
		}
		guess = next
	}
	return guess, nil
}

func buildDateLabels(from, to string, maxDays int) ([]string, error) {
	dates := make([]string, 0)
	current := from
	for current <= to {
		dates = append(dates, current)
		if len(dates) > maxDays {
			return nil, limitError("Date range cannot exceed " + itoa(maxDays) + " days")
		}
		next, err := shiftDateLabel(current, 1)
		if err != nil {
			return nil, err
		}
		current = next
	}
	return dates, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// ResolveAiUsageWindow mirrors resolveAiUsageWindow.
func ResolveAiUsageWindow(input ResolveWindowInput) (AiUsageWindow, error) {
	location, timeZone, err := loadTimeZone(input.TimeZone)
	if err != nil {
		return AiUsageWindow{}, err
	}
	now := time.Now().UTC()
	if input.Now != nil {
		now = *input.Now
	}
	today := formatLocalDate(now, location)
	maxDays := input.MaxDays
	if maxDays == 0 {
		maxDays = aiUsageDefaultMaxRangeDays
	}
	maxDays = maxInt(1, minInt(AIUsageMaxRangeDays, maxDays))

	if (input.From != "") != (input.To != "") {
		return AiUsageWindow{}, validationError("from and to must be provided together")
	}
	to := input.To
	if to == "" {
		to = today
	}
	from := input.From
	if from == "" {
		shifted, err := shiftDateLabel(to, -(aiUsageDefaultRangeDays - 1))
		if err != nil {
			return AiUsageWindow{}, err
		}
		from = shifted
	}
	if _, err := parseDateLabel(from, "from"); err != nil {
		return AiUsageWindow{}, err
	}
	if _, err := parseDateLabel(to, "to"); err != nil {
		return AiUsageWindow{}, err
	}
	if from > to {
		return AiUsageWindow{}, validationError("from must be on or before to")
	}
	if to > today {
		return AiUsageWindow{}, validationError("to cannot be in the future")
	}
	if from < shiftDateLabelNoErr(today, -(maxDays-1)) {
		return AiUsageWindow{}, limitError("Usage history for this plan is limited to " + itoa(maxDays) + " days")
	}
	days, err := buildDateLabels(from, to, maxDays)
	if err != nil {
		return AiUsageWindow{}, err
	}
	startTimestamp, err := zonedStartOfDay(from, location)
	if err != nil {
		return AiUsageWindow{}, err
	}
	endDate := shiftDateLabelNoErr(to, 1)
	endTimestampExclusive, err := zonedStartOfDay(endDate, location)
	if err != nil {
		return AiUsageWindow{}, err
	}
	return AiUsageWindow{
		From: from, To: to, TimeZone: timeZone,
		StartTimestamp: startTimestamp, EndTimestampExclusive: endTimestampExclusive,
		Days: days,
	}, nil
}

func billingPeriodFromWindow(window AiUsageWindow, source AiUsagePeriodSource) AiUsageBillingPeriod {
	return AiUsageBillingPeriod{
		Source:       source,
		StartsAt:     isoMillis(window.StartTimestamp),
		EndsAt:       isoMillis(window.EndTimestampExclusive),
		EndExclusive: true,
		From:         window.From, To: window.To,
		TotalDayCount:   len(window.Days),
		ElapsedDayCount: len(window.Days),
	}
}

func validDatePointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	truncated := value.UTC().Truncate(time.Millisecond)
	return &truncated
}

func findCurrentSubscriptionPeriod(subscriptions []PolarSubscriptionPeriod, now time.Time) *DateRange {
	type candidate struct {
		start, end time.Time
	}
	candidates := make([]candidate, 0)
	for _, subscription := range subscriptions {
		statusAllowed := subscription.Status == nil || *subscription.Status == "active" || *subscription.Status == "trialing"
		if !statusAllowed {
			continue
		}
		start, startOK := parseDateValue(subscription.CurrentPeriodStart)
		end, endOK := parseDateValue(subscription.CurrentPeriodEnd)
		if !startOK || !endOK {
			continue
		}
		if start.After(now) || !now.Before(end) || !start.Before(end) {
			continue
		}
		candidates = append(candidates, candidate{start: start, end: end})
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].start.After(candidates[j].start)
	})
	return &DateRange{Start: candidates[0].start, End: candidates[0].end}
}

func addUtcCalendarMonths(anchor time.Time, months int) time.Time {
	anchor = anchor.UTC()
	targetYear, targetMonth := anchor.Year(), int(anchor.Month())-1+months
	year := targetYear + targetMonth/12
	monthIndex := targetMonth % 12
	if monthIndex < 0 {
		monthIndex += 12
		year--
	}
	month := time.Month(monthIndex + 1)
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	day := anchor.Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), time.UTC)
}

// ResolveFreeCreditPeriod mirrors resolveFreeCreditPeriod.
func ResolveFreeCreditPeriod(anchor time.Time, now time.Time) *DateRange {
	anchor = anchor.UTC().Truncate(time.Millisecond)
	now = now.UTC().Truncate(time.Millisecond)
	if anchor.After(now) {
		return nil
	}
	monthOffset := (now.UTC().Year()-anchor.UTC().Year())*12 + int(now.UTC().Month()) - int(anchor.UTC().Month())
	start := addUtcCalendarMonths(anchor, monthOffset)
	if start.After(now) {
		monthOffset--
		start = addUtcCalendarMonths(anchor, monthOffset)
	}
	return &DateRange{Start: start, End: addUtcCalendarMonths(anchor, monthOffset+1)}
}

func usagePeriodFromBoundaries(source AiUsagePeriodSource, start, end, now time.Time, location *time.Location, timeZone string) (AiUsagePeriodResolution, error) {
	from := formatLocalDate(start, location)
	periodTo := formatLocalDate(end.Add(-time.Millisecond), location)
	elapsedBoundary := now
	if elapsedBoundary.After(end) {
		elapsedBoundary = end
	}
	elapsedBoundary = elapsedBoundary.Add(-time.Millisecond)
	if elapsedBoundary.Before(start) {
		elapsedBoundary = start
	}
	elapsedTo := formatLocalDate(elapsedBoundary, location)
	days, err := buildDateLabels(from, elapsedTo, aiUsageMaxSubscriptionDates)
	if err != nil {
		return AiUsagePeriodResolution{}, err
	}
	totalDays, err := buildDateLabels(from, periodTo, aiUsageMaxSubscriptionDates)
	if err != nil {
		return AiUsagePeriodResolution{}, err
	}
	return AiUsagePeriodResolution{
		Window: AiUsageWindow{
			From: from, To: elapsedTo, TimeZone: timeZone,
			StartTimestamp: start, EndTimestampExclusive: end, Days: days,
		},
		BillingPeriod: AiUsageBillingPeriod{
			Source:   source,
			StartsAt: isoMillis(start), EndsAt: isoMillis(end),
			EndExclusive: true, From: from, To: periodTo,
			TotalDayCount: len(totalDays), ElapsedDayCount: len(days),
		},
	}, nil
}

// ResolveAiUsagePeriod mirrors resolveAiUsagePeriod.
func ResolveAiUsagePeriod(ctx context.Context, input ResolvePeriodInput) (AiUsagePeriodResolution, error) {
	location, timeZone, err := loadTimeZone(input.TimeZone)
	if err != nil {
		return AiUsagePeriodResolution{}, err
	}
	now := time.Now().UTC()
	if input.Now != nil {
		now = *input.Now
	}
	if input.From != "" || input.To != "" {
		window, err := ResolveAiUsageWindow(ResolveWindowInput{
			From: input.From, To: input.To, TimeZone: timeZone, Now: &now, MaxDays: input.MaxDays,
		})
		if err != nil {
			return AiUsagePeriodResolution{}, err
		}
		return AiUsagePeriodResolution{Window: window, BillingPeriod: billingPeriodFromWindow(window, PeriodCustom)}, nil
	}
	if anchor := validDatePointer(input.FreePeriodAnchor); anchor != nil {
		if freePeriod := ResolveFreeCreditPeriod(*anchor, now); freePeriod != nil {
			return usagePeriodFromBoundaries(PeriodFreeMonthly, freePeriod.Start, freePeriod.End, now, location, timeZone)
		}
	}
	if input.CustomerID != "" {
		if input.GetCustomerState == nil {
			return AiUsagePeriodResolution{}, validationError("getCustomerState is required to resolve subscription usage period")
		}
		state, err := input.GetCustomerState(ctx, input.CustomerID)
		if err != nil {
			return AiUsagePeriodResolution{}, err
		}
		if subscription := findCurrentSubscriptionPeriod(state.ActiveSubscriptions, now); subscription != nil {
			return usagePeriodFromBoundaries(PeriodSubscription, subscription.Start, subscription.End, now, location, timeZone)
		}
	}
	window, err := ResolveAiUsageWindow(ResolveWindowInput{TimeZone: timeZone, Now: &now})
	if err != nil {
		return AiUsagePeriodResolution{}, err
	}
	return AiUsagePeriodResolution{Window: window, BillingPeriod: billingPeriodFromWindow(window, PeriodRolling30Day)}, nil
}
