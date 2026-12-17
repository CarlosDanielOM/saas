package supervisor

import (
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/core"
)

const (
	// ShutdownGrace is the one grace period all children share after SIGTERM.
	ShutdownGrace = 25 * time.Second
	// KillWait bounds how long a SIGKILLed child may take to be reaped.
	KillWait = 2 * time.Second

	defaultRestartDelay = 5 * time.Second
	minRestartDelay     = time.Second
	restartDelayEnv     = "CRON_WORKER_RESTART_DELAY_MS"
)

// Config is the supervisor's command-line and environment configuration.
type Config struct {
	Once, DryRun bool
	RestartDelay time.Duration
}

// singleRun reports whether children run exactly once: --once, and also
// --dry-run, whose children print and exit and must never be relaunched.
func (c Config) singleRun() bool { return c.Once || c.DryRun }

func resolveConfig(vars core.Vars, args []string) Config {
	cfg := Config{Once: hasFlag(args, "--once"), DryRun: hasFlag(args, "--dry-run"), RestartDelay: defaultRestartDelay}
	// TS: Number(env.CRON_WORKER_RESTART_DELAY_MS || 5000), then max(1000, n) when finite.
	raw, ok := vars.Lookup(restartDelayEnv)
	if !ok || raw == "" {
		return cfg
	}
	ms, valid := jsNumber(raw)
	if !valid || math.IsInf(ms, 0) {
		return cfg
	}
	cfg.RestartDelay = minRestartDelay
	if limit := float64(math.MaxInt64) / float64(time.Millisecond); ms >= limit {
		cfg.RestartDelay = time.Duration(math.MaxInt64)
	} else if d := time.Duration(ms * float64(time.Millisecond)); d > minRestartDelay {
		cfg.RestartDelay = d
	}
	return cfg
}

func hasFlag(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

// jsNumber follows JavaScript Number(string): surrounding JS white space is
// ignored, an empty string is 0, 0x/0o/0b integers and decimal literals with
// an optional sign, fraction, exponent or Infinity are accepted. It returns
// false where JavaScript yields NaN.
func jsNumber(raw string) (float64, bool) {
	s := strings.TrimFunc(raw, isJSSpace)
	if s == "" {
		return 0, true
	}
	if len(s) > 2 && s[0] == '0' {
		base := 0
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			return radixNumber(s[2:], base)
		}
	}
	body := strings.TrimLeft(s, "+-")
	if len(s)-len(body) > 1 {
		return 0, false
	}
	if body == "Infinity" {
		if s[0] == '-' {
			return math.Inf(-1), true
		}
		return math.Inf(1), true
	}
	if !isDecimalLiteral(body) {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil && !math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

func radixNumber(digits string, base int) (float64, bool) {
	n := 0.0
	for _, r := range digits {
		d := strings.IndexRune("0123456789abcdef", r|0x20)
		if r < '0' || d < 0 || d >= base {
			return 0, false
		}
		n = n*float64(base) + float64(d)
	}
	return n, true
}

// isDecimalLiteral accepts digits[.digits][e[+-]digits] and .digits forms.
func isDecimalLiteral(s string) bool {
	i, mantissa := 0, 0
	for i < len(s) && isDigit(s[i]) {
		i, mantissa = i+1, mantissa+1
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && isDigit(s[i]) {
			i, mantissa = i+1, mantissa+1
		}
	}
	if mantissa == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		exponent := 0
		for i < len(s) && isDigit(s[i]) {
			i, exponent = i+1, exponent+1
		}
		if exponent == 0 {
			return false
		}
	}
	return i == len(s)
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// isJSSpace is ECMAScript WhiteSpace plus LineTerminator.
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
