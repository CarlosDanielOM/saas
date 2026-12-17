package defense

import (
	"encoding/json"
	"math"
	"testing"
)

func TestCalculateDefenseBaselineParity(t *testing.T) {
	days := make([]BaselineDay, 30)
	streams := make([]BaselineStream, 30)
	for i := 0; i < 30; i++ {
		day := "2026-01-" + baselineTwoDigits(i+1)
		days[i] = BaselineDay{Day: day, Follows: 20000}
		streams[i] = BaselineStream{Day: day, Follows: 20000, Count: 1}
	}
	result := CalculateDefenseBaseline(days, streams, nil, 123)
	if result.AverageDaily != 20000 || result.AttackThreshold == nil || *result.AttackThreshold != 40000 || result.CalculatedAt != 123 {
		t.Fatalf("20k baseline = %+v", result)
	}
	sparse := CalculateDefenseBaseline(days, streams[:3], nil, 0)
	if sparse.AttackThreshold == nil || *sparse.AttackThreshold != 40000 {
		t.Fatalf("sparse stream baseline = %+v", sparse)
	}
	withAttack := append([]BaselineDay{}, days[:29]...)
	withAttack = append(withAttack, BaselineDay{Day: days[29].Day, Follows: 10000000})
	excluded := CalculateDefenseBaseline(withAttack, streams, []string{days[29].Day}, 0)
	if excluded.AverageDaily != 20000 || excluded.AttackThreshold == nil || *excluded.AttackThreshold != 40000 {
		t.Fatalf("excluded-day baseline = %+v", excluded)
	}
	if got := CalculateDefenseBaseline(days[:6], streams[:6], nil, 0); got.AttackThreshold != nil {
		t.Fatalf("six-day baseline should wait for manual attack: %+v", got)
	}
	if got := CalculateDefenseBaseline(days, streams[:2], nil, 0); got.AttackThreshold != nil {
		t.Fatalf("two-stream baseline should wait for manual attack: %+v", got)
	}
	smallDays := make([]BaselineDay, 30)
	smallStreams := make([]BaselineStream, 30)
	for i := range smallDays {
		day := "2026-02-" + baselineTwoDigits(i+1)
		smallDays[i] = BaselineDay{Day: day, Follows: 1}
		smallStreams[i] = BaselineStream{Day: day, Follows: 1, Count: 1}
	}
	if got := CalculateDefenseBaseline(smallDays, smallStreams, nil, 0); got.AttackThreshold == nil || *got.AttackThreshold != 500 {
		t.Fatalf("floor baseline = %+v", got)
	}
}

func TestCalculateDefenseBaselineMultibyteExclusionAndJSON(t *testing.T) {
	days := []BaselineDay{
		{Day: "2026-03-01", Follows: 100},
		{Day: "攻击日🚀", Follows: 500},
	}
	streams := []BaselineStream{
		{Day: "2026-03-01", Follows: 100, Count: 1},
		{Day: "攻击日🚀", Follows: 500, Count: 1},
	}
	excluded := CalculateDefenseBaseline(days, streams, []string{"攻击日🚀"}, 0)
	if excluded.SampleDays != 1 || excluded.StreamCount != 1 || excluded.ExcludedDays != 1 {
		t.Fatalf("multibyte exclusion = %+v", excluded)
	}
	if math.Abs(excluded.AverageDaily-100.0/29.0) > 1e-9 {
		t.Fatalf("averageDaily = %v", excluded.AverageDaily)
	}
	nullThreshold := CalculateDefenseBaseline(days[:1], streams[:1], nil, 123)
	encoded, err := json.Marshal(nullThreshold)
	if err != nil {
		t.Fatalf("marshal baseline: %v", err)
	}
	const want = `{"calculatedAt":123,"averageDaily":3.3333333333333335,"averageStream":100,"sampleDays":1,"streamCount":1,"excludedDays":0,"attackThreshold":null}`
	if string(encoded) != want {
		t.Fatalf("baseline JSON = %s, want %s", encoded, want)
	}
}

func baselineTwoDigits(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}
