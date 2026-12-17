package main

import (
	"fmt"
	"sort"
	"strings"
)

func (a *auditor) checkReviewCandidates(funcs []funcInfo) {
	meaningful := make([]funcInfo, 0, len(funcs))
	for _, f := range funcs {
		if f.Meaningful && f.Norm != "" {
			meaningful = append(meaningful, f)
		}
	}
	sort.SliceStable(meaningful, func(i, j int) bool {
		if meaningful[i].File != meaningful[j].File {
			return meaningful[i].File < meaningful[j].File
		}
		if meaningful[i].Line != meaningful[j].Line {
			return meaningful[i].Line < meaningful[j].Line
		}
		if meaningful[i].Name != meaningful[j].Name {
			return meaningful[i].Name < meaningful[j].Name
		}
		return meaningful[i].Norm < meaningful[j].Norm
	})

	reportedPairs := map[string]bool{}

	exactGroups := map[string][]funcInfo{}
	for _, f := range meaningful {
		exactGroups[f.Norm] = append(exactGroups[f.Norm], f)
	}
	for _, key := range sortedKeys(exactGroups) {
		group := exactGroups[key]
		base, ok := firstFunc(group)
		if !ok {
			continue
		}
		seenFiles := map[string]bool{base.File: true}
		for _, other := range group {
			if other.File == base.File || seenFiles[other.File] {
				continue
			}
			seenFiles[other.File] = true
			pair := filePairKey(base.File, other.File)
			reportedPairs[pair] = true
			a.add(Finding{
				Severity: SeverityReview,
				Rule:     "duplicate-function",
				Path:     base.File,
				Line:     base.Line,
				Symbol:   base.Name,
				Message:  fmt.Sprintf("normalized body duplicates %s:%d (%s)", other.File, other.Line, other.Name),
			})
		}
	}

	shapeGroups := map[string][]funcInfo{}
	for _, f := range meaningful {
		if f.Tokens >= 40 && f.Stmts >= 4 && f.Shape != "" {
			shapeGroups[f.Shape] = append(shapeGroups[f.Shape], f)
		}
	}
	for _, key := range sortedKeys(shapeGroups) {
		group := shapeGroups[key]
		distinctNorms := map[string]bool{}
		for _, f := range group {
			distinctNorms[f.Norm] = true
		}
		if len(distinctNorms) < 2 {
			continue
		}
		base, ok := firstFunc(group)
		if !ok {
			continue
		}
		seenFiles := map[string]bool{base.File: true}
		for _, other := range group {
			if other.File == base.File || seenFiles[other.File] {
				continue
			}
			pair := filePairKey(base.File, other.File)
			if reportedPairs[pair] {
				seenFiles[other.File] = true
				continue
			}
			seenFiles[other.File] = true
			reportedPairs[pair] = true
			a.add(Finding{
				Severity: SeverityReview,
				Rule:     "duplicate-function",
				Path:     base.File,
				Line:     base.Line,
				Symbol:   base.Name,
				Message:  fmt.Sprintf("similar normalized body duplicates %s:%d (%s)", other.File, other.Line, other.Name),
			})
		}
	}

	checkSharedHelpers(a, funcs)
}

func firstFunc(group []funcInfo) (funcInfo, bool) {
	if len(group) == 0 {
		return funcInfo{}, false
	}
	base := group[0]
	hasOtherFile := false
	for _, f := range group[1:] {
		if f.File != base.File {
			hasOtherFile = true
			break
		}
	}
	return base, hasOtherFile
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func filePairKey(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return a + "\x00" + b
}

func checkSharedHelpers(a *auditor, funcs []funcInfo) {
	jobFuncs := make([]funcInfo, 0, len(funcs))
	for _, f := range funcs {
		if !f.IsMethod && isJobPackage(f.Dir, f.Pkg) {
			jobFuncs = append(jobFuncs, f)
		}
	}
	sort.SliceStable(jobFuncs, func(i, j int) bool {
		if jobFuncs[i].Dir != jobFuncs[j].Dir {
			return jobFuncs[i].Dir < jobFuncs[j].Dir
		}
		if jobFuncs[i].File != jobFuncs[j].File {
			return jobFuncs[i].File < jobFuncs[j].File
		}
		if jobFuncs[i].Line != jobFuncs[j].Line {
			return jobFuncs[i].Line < jobFuncs[j].Line
		}
		return jobFuncs[i].BaseName < jobFuncs[j].BaseName
	})

	reportedPairs := map[string]bool{}
	byName := map[string][]funcInfo{}
	for _, f := range jobFuncs {
		name := normalizeHelperName(f.BaseName)
		if isIgnoredHelperName(name) {
			continue
		}
		byName[name] = append(byName[name], f)
	}
	for _, name := range sortedKeys(byName) {
		group := byName[name]
		base, dirs, ok := firstInDistinctDirs(group)
		if !ok || len(dirs) < 2 {
			continue
		}
		substantive := isHelperLikeName(name)
		for _, f := range group {
			if f.Meaningful {
				substantive = true
				break
			}
		}
		if !substantive {
			continue
		}
		for _, other := range group {
			if other.Dir != base.Dir {
				reportedPairs[dirPairKey(base.Dir, other.Dir)] = true
			}
		}
		a.add(Finding{
			Severity: SeverityReview,
			Rule:     "shared-helper",
			Path:     base.File,
			Line:     base.Line,
			Symbol:   base.BaseName,
			Message:  fmt.Sprintf("helper %q appears in job packages %s; consider a shared file/package", base.BaseName, strings.Join(dirs, ", ")),
		})
	}

	byBody := map[string][]funcInfo{}
	for _, f := range jobFuncs {
		if f.Meaningful && f.Norm != "" {
			byBody[f.Norm] = append(byBody[f.Norm], f)
		}
	}
	for _, key := range sortedKeys(byBody) {
		group := byBody[key]
		base, dirs, ok := firstInDistinctDirs(group)
		if !ok || len(dirs) < 2 {
			continue
		}
		allPairsKnown := true
		for _, other := range group {
			if other.Dir == base.Dir {
				continue
			}
			pair := dirPairKey(base.Dir, other.Dir)
			if !reportedPairs[pair] {
				allPairsKnown = false
				reportedPairs[pair] = true
			}
		}
		if allPairsKnown {
			continue
		}
		a.add(Finding{
			Severity: SeverityReview,
			Rule:     "shared-helper",
			Path:     base.File,
			Line:     base.Line,
			Symbol:   base.Name,
			Message:  fmt.Sprintf("duplicated helper body across job packages %s; consider a shared file/package", strings.Join(dirs, ", ")),
		})
	}
}

func firstInDistinctDirs(group []funcInfo) (funcInfo, []string, bool) {
	if len(group) == 0 {
		return funcInfo{}, nil, false
	}
	base := group[0]
	seen := map[string]bool{base.Dir: true}
	dirs := []string{base.Dir}
	for _, f := range group[1:] {
		if seen[f.Dir] {
			continue
		}
		seen[f.Dir] = true
		dirs = append(dirs, f.Dir)
	}
	sort.Strings(dirs)
	return base, dirs, len(dirs) >= 2
}

func dirPairKey(a, b string) string {
	if b < a {
		a, b = b, a
	}
	return a + "\x00" + b
}

func normalizeHelperName(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, "_", ""))
}

func isHelperLikeName(name string) bool {
	for _, token := range []string{
		"helper", "util", "common", "parse", "format", "normalize", "convert",
		"encode", "decode", "retry", "backoff", "sleep", "wait", "date", "time",
		"string", "json", "sanitize", "calc", "compute", "hash", "load", "save",
		"fetch", "send", "read", "write", "check", "validate", "build", "clean",
		"trim", "split", "join", "merge", "clone",
	} {
		if strings.Contains(name, token) {
			return true
		}
	}
	return false
}

func isIgnoredHelperName(name string) bool {
	switch name {
	case "main", "run", "runjob", "runworker", "runonce", "start", "stop",
		"init", "close", "new", "newjob", "newjobhandler", "newworker",
		"name", "handle", "handlejob", "execute", "exec", "process",
		"processjob", "worker", "job", "serve", "setup", "config",
		"configure", "register", "routes", "interval", "schedule",
		"description", "id", "string", "error":
		return true
	}
	return false
}

func isJobPackage(dir, pkg string) bool {
	if dir == "" {
		return false
	}
	lowerDir := strings.ToLower(dir)
	segs := strings.Split(lowerDir, "/")
	for _, seg := range segs {
		switch seg {
		case "shared", "common", "util", "utils", "platform", "lib", "helpers":
			return false
		}
	}
	lowerPkg := strings.ToLower(pkg)
	if strings.Contains(lowerPkg, "shared") || strings.Contains(lowerPkg, "common") || strings.Contains(lowerPkg, "util") {
		return false
	}
	hasJob := false
	for _, seg := range segs {
		switch seg {
		case "job", "jobs", "worker", "workers", "cron", "task", "tasks":
			hasJob = true
		}
		if strings.HasSuffix(seg, "-job") || strings.HasSuffix(seg, "_job") ||
			strings.HasPrefix(seg, "job-") || strings.HasPrefix(seg, "job_") ||
			strings.HasSuffix(seg, "-worker") || strings.HasSuffix(seg, "_worker") ||
			strings.HasPrefix(seg, "worker-") || strings.HasPrefix(seg, "worker_") {
			hasJob = true
		}
		if strings.Contains(seg, "job") || strings.Contains(seg, "worker") || strings.Contains(seg, "cron") {
			hasJob = true
		}
		if hasJob {
			break
		}
	}
	if !hasJob {
		if lowerPkg == "job" || lowerPkg == "jobs" || lowerPkg == "worker" || lowerPkg == "workers" ||
			strings.HasSuffix(lowerPkg, "job") || strings.HasSuffix(lowerPkg, "jobs") ||
			strings.HasSuffix(lowerPkg, "worker") || strings.HasSuffix(lowerPkg, "workers") {
			hasJob = true
		}
	}
	return hasJob
}
