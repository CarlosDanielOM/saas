package goals

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// Local midnight may be skipped or repeated. Locate the first millisecond
// whose local year/month is the requested month, using a UTC search window.
type period struct {
	key, next  string
	start, end int64
}

func monthStart(nominal time.Time, zone *time.Location) int64 {
	lo, hi := nominal.Add(-48*time.Hour).UnixMilli(), nominal.Add(48*time.Hour).UnixMilli()
	index := nominal.Year()*12 + int(nominal.Month())
	for lo < hi {
		mid := lo + (hi-lo)/2
		local := time.UnixMilli(mid).In(zone)
		if local.Year()*12+int(local.Month()) < index {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}
func month(key string, zone *time.Location) (period, error) {
	first, err := time.Parse("2006-01", key)
	if err != nil {
		return period{}, err
	}
	next := first.AddDate(0, 1, 0)
	return period{key: key, next: next.Format("2006-01"), start: monthStart(first, zone), end: monthStart(next, zone)}, nil
}
func monthKey(at int64, zone *time.Location) string {
	return time.UnixMilli(at).In(zone).Format("2006-01")
}

var locations = struct {
	sync.Mutex
	entries map[string]*time.Location
}{entries: map[string]*time.Location{}}

func location(name string) (*time.Location, error) {
	if name == "" || name == "Local" || strings.HasPrefix(name, "+") || strings.HasPrefix(name, "-") {
		return nil, errors.New("invalid goal time zone")
	}
	locations.Lock()
	defer locations.Unlock()
	if loc := locations.entries[name]; loc != nil {
		return loc, nil
	}
	zone, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	if len(locations.entries) >= 128 {
		clear(locations.entries)
	}
	locations.entries[name] = zone
	return zone, nil
}
