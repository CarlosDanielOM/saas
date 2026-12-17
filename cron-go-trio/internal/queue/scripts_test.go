package queue

import (
	"regexp"
	"testing"
)

// The fakes execute scripts by name, so pin the Lua that production runs:
// each property the fakes rely on must be present in the source.
func TestScriptSourcesKeepTheirAtomicGuarantees(t *testing.T) {
	cases := []struct {
		script   *Script
		patterns []string
	}{
		{EnqueueDeduplicated, []string{
			`redis\.call\('EXISTS', KEYS\[3\]\) == 1 then return 0`,
			`redis\.call\('SET', KEYS\[1\], '1', 'NX', 'EX', ARGV\[1\]\)`,
			`redis\.pcall\('SET', KEYS\[3\], '1'\)`,
			`redis\.pcall\('LPUSH', KEYS\[2\], ARGV\[2\]\)`,
			`(?s)pushed\.err then\s+redis\.call\('DEL', KEYS\[1\]\)\s+if KEYS\[3\] then redis\.call\('DEL', KEYS\[3\]\)`,
			`redis\.error_reply`,
		}},
		{PublishDurable, []string{
			`redis\.call\('LPOS', KEYS\[1\], ARGV\[1\], 'MAXLEN', ARGV\[2\]\)`,
			`if not found then redis\.call\('LPUSH', KEYS\[1\], ARGV\[1\]\)`,
			`if KEYS\[2\] then redis\.call\('SET', KEYS\[2\], '1'\)`,
		}},
		{AcknowledgeClaim, []string{`GET', KEYS\[1\]\) ~= ARGV\[1\] then return -1`, `LREM', KEYS\[2\], 1, ARGV\[2\]`, `#KEYS > 2 then redis\.call\('DEL', KEYS\[3\]\)`}},
		{RequeueClaim, []string{`then return -1`, `LPOS', KEYS\[2\], ARGV\[2\]\) then return 0`, `pcall\('LPUSH', KEYS\[3\], ARGV\[3\]\)`, `return redis\.call\('LREM', KEYS\[2\], 1, ARGV\[2\]\)`}},
		{DeadLetterClaim, []string{`then return -1`, `pcall\('RPUSH', KEYS\[3\], ARGV\[3\]\)`, `#KEYS > 3 then redis\.call\('DEL', KEYS\[4\]\)`}},
		{RecoverClaim, []string{`then return -1`, `RPOPLPUSH', KEYS\[2\], KEYS\[3\]`}},
		{ExtendLock, []string{`GET', KEYS\[1\]\) == ARGV\[1\]`, `EXPIRE', KEYS\[1\], ARGV\[2\]`}},
		{ReleaseLock, []string{`GET', KEYS\[1\]\) == ARGV\[1\]`, `DEL', KEYS\[1\]`}},
	}
	names := map[string]bool{}
	for _, c := range cases {
		if names[c.script.Name] {
			t.Fatalf("duplicate script name %s", c.script.Name)
		}
		names[c.script.Name] = true
		for _, pattern := range c.patterns {
			if !regexp.MustCompile(pattern).MatchString(c.script.Source) {
				t.Errorf("%s lost %q", c.script.Name, pattern)
			}
		}
	}
}
