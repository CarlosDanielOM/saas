package ast

import (
	"context"
	"errors"
	"strings"
)

const responsesName = "responses"

// maxViewerLookups bounds other-viewer lookups per run.
const maxViewerLookups = 25

func stripVarPrefix(name string, storage Storage) string {
	switch storage {
	case StorageDBUser:
		return strings.TrimPrefix(name, "**")
	case StorageDB:
		if strings.HasPrefix(name, "*") && !strings.HasPrefix(name, "**") {
			return name[1:]
		}
	case StorageCacheUser:
		return strings.TrimPrefix(name, "##")
	case StorageCache:
		if strings.HasPrefix(name, "#") && !strings.HasPrefix(name, "##") {
			return name[1:]
		}
	}
	return name
}

// CacheVariableKey is the cache key of a #x / ##x variable.
func CacheVariableKey(platform, broadcasterID, name, userID string) string {
	key := platform + ":" + broadcasterID + ":variable:" + name
	if userID != "" {
		key += ":id:" + userID
	}
	return key
}

func (ec *ExecutionContext) cacheKey(name, userID string) string {
	return CacheVariableKey(ec.Platform, ec.BroadcasterID, name, userID)
}

func isUserStorage(s Storage) bool { return s == StorageCacheUser || s == StorageDBUser }

// invalidSelfID matches ^(?:unknown|0)$ (case-insensitive) or any ':' or
// whitespace.
func invalidSelfID(id string) bool {
	if id == "" || strings.EqualFold(id, "unknown") || id == "0" {
		return true
	}
	return strings.Contains(id, ":") || containsSpace(id)
}

// validViewerID matches ^[1-9]\d{0,29}$.
func validViewerID(id string) bool {
	return len(id) >= 1 && len(id) <= 30 && id[0] != '0' && allDigits(id)
}

// resolveTarget resolves the user a variable operation addresses, once per
// operation. "" is the channel scope; ok false means no valid user.
func (e *Engine) resolveTarget(ctx context.Context, ec *ExecutionContext, storage Storage, selector *Node) (string, bool, *ExecutionContext, error) {
	if !isUserStorage(storage) {
		return "", true, ec, nil
	}
	raw := ""
	if selector != nil {
		v, out, err := e.eval(ctx, selector, ec)
		if err != nil {
			return "", false, out, err
		}
		ec = out
		raw = Trim(Text(v))
	}
	login := Lower(strings.TrimPrefix(raw, "@"))
	emptyArgument := raw == "" && selector != nil && (isEmptyLiteral(selector) ||
		(selector.Type == NodeGetVar && strings.HasPrefix(selector.Name, "cmd_arg_") && hasVariable(ec, selector.Name)))
	// $(user) may be a localized display name that cannot be a login.
	localizedSelf := !isASCII(raw) && raw == ec.UserDisplayName
	if ec.BroadcasterID == "" {
		return "", false, ec, nil
	}
	if selector != nil && !emptyArgument && !localizedSelf && !isLogin(strings.TrimPrefix(raw, "@"), 1, 25) {
		return "", false, ec, nil
	}
	self := Lower(strings.TrimPrefix(Trim(ec.UserLogin), "@"))
	if selector == nil || emptyArgument || localizedSelf || login == self {
		if invalidSelfID(ec.UserID) {
			return "", false, ec, nil
		}
		return ec.UserID, true, ec, nil
	}
	id, ok, err := e.lookupViewer(ctx, ec, login)
	return id, ok, ec, err
}

func hasVariable(ec *ExecutionContext, name string) bool {
	_, ok := ec.Variables[name]
	return ok
}

// lookupViewer memoizes a fresh Twitch lookup per run (failures too) and
// never more than maxViewerLookups logins per run.
func (e *Engine) lookupViewer(ctx context.Context, ec *ExecutionContext, login string) (string, bool, error) {
	key := "variableViewer:" + login
	if !ec.Run.hasRead(key) {
		all, viewers := ec.Run.readCount("variableViewer:")
		if all >= maxViewerLookups && viewers >= maxViewerLookups {
			return "", false, nil
		}
	}
	v, err := ec.Run.SharedRead(ctx, key, func(ctx context.Context) (any, error) {
		if e.viewers == nil {
			return "", nil
		}
		lookupCtx, cancel := context.WithTimeout(ctx, ViewerLookupTimeout)
		defer cancel()
		viewer, found, err := e.viewers.LookupViewer(lookupCtx, login)
		if err != nil {
			e.logWarn("AST viewer lookup failed", map[string]any{"login": login, "error": err.Error()})
			return "", nil
		}
		if !found || Lower(viewer.Login) != login || !validViewerID(viewer.ID) {
			return "", nil
		}
		return viewer.ID, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return "", false, nil
	}
	id, _ := v.(string)
	return id, id != "", nil
}

func (e *Engine) cacheGet(ctx context.Context, ec *ExecutionContext, key string) (string, error) {
	c := e.cacheFor(ec)
	if c == nil {
		return "", &StoreError{Op: "cache get", Err: errors.New("no cache store")}
	}
	v, _, err := c.Get(ctx, key)
	if err != nil {
		return "", &StoreError{Op: "cache get", Err: err}
	}
	return v, nil
}

func (e *Engine) cacheSet(ctx context.Context, ec *ExecutionContext, key, value string) error {
	c := e.cacheFor(ec)
	if c == nil {
		return &StoreError{Op: "cache set", Err: errors.New("no cache store")}
	}
	if err := c.Set(ctx, key, value, CacheVariableTTL); err != nil {
		return &StoreError{Op: "cache set", Err: err}
	}
	return nil
}

func (e *Engine) cacheExists(ctx context.Context, ec *ExecutionContext, key string) (bool, error) {
	c := e.cacheFor(ec)
	if c == nil {
		return false, &StoreError{Op: "cache exists", Err: errors.New("no cache store")}
	}
	ok, err := c.Exists(ctx, key)
	if err != nil {
		return false, &StoreError{Op: "cache exists", Err: err}
	}
	return ok, nil
}

func (e *Engine) cacheDel(ctx context.Context, ec *ExecutionContext, key string) error {
	c := e.cacheFor(ec)
	if c == nil {
		return &StoreError{Op: "cache del", Err: errors.New("no cache store")}
	}
	if err := c.Del(ctx, key); err != nil {
		return &StoreError{Op: "cache del", Err: err}
	}
	return nil
}

// loadPersistent reads through the store; failures read as "".
func (e *Engine) loadPersistent(ctx context.Context, ec *ExecutionContext, name, userID string) string {
	if ec.Store == nil {
		return ""
	}
	v, err := ec.Store.Load(ctx, name, userID)
	if err != nil {
		e.logError("Error loading AST scoped variable", map[string]any{
			"channelID": ec.BroadcasterID, "userId": userID, "variableName": name, "error": err.Error()})
		return ""
	}
	return v
}

func (e *Engine) getValue(ctx context.Context, ec *ExecutionContext, name string, storage Storage, userID string) (string, error) {
	stripped := stripVarPrefix(name, storage)
	switch storage {
	case StorageMemory:
		if v, ok := ec.Variables[stripped]; ok && v != nil {
			return JSString(v), nil
		}
		if arr, ok := ec.Arrays[stripped]; ok && arr != nil {
			return StringifyJSON(arr), nil
		}
		return "", nil
	case StorageCache, StorageCacheUser:
		return e.cacheGet(ctx, ec, ec.cacheKey(stripped, userID))
	case StorageDB:
		if v, ok := ec.CommandVariables[stripped]; ok {
			return v, nil
		}
		if v := e.loadPersistent(ctx, ec, stripped, ""); v != "" {
			ec.CommandVariables[stripped] = v
			return v, nil
		}
		return "", nil
	case StorageDBUser:
		key := ec.cacheKey(stripped, userID)
		if v, ok := ec.UserCommandVariables[key]; ok {
			return v, nil
		}
		if v := e.loadPersistent(ctx, ec, stripped, userID); v != "" {
			ec.UserCommandVariables[key] = v
			return v, nil
		}
		return "", nil
	}
	return "", nil
}

func (e *Engine) getArray(ctx context.Context, ec *ExecutionContext, name string, storage Storage, userID string) ([]Value, error) {
	if name == responsesName && storage == StorageMemory {
		return stringsToValues(ec.Run.Responses()), nil
	}
	v, err := e.getValue(ctx, ec, name, storage, userID)
	if err != nil {
		return nil, err
	}
	return parseStoredArray(v), nil
}

func stringsToValues(list []string) []Value {
	out := make([]Value, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

func (e *Engine) keyExists(ctx context.Context, ec *ExecutionContext, name string, storage Storage, userID string) (bool, error) {
	stripped := stripVarPrefix(name, storage)
	switch storage {
	case StorageMemory:
		if _, ok := ec.Variables[stripped]; ok {
			return true, nil
		}
		_, ok := ec.Arrays[stripped]
		return ok, nil
	case StorageCache, StorageCacheUser:
		return e.cacheExists(ctx, ec, ec.cacheKey(stripped, userID))
	case StorageDB, StorageDBUser:
		v, err := e.getValue(ctx, ec, name, storage, userID)
		return v != "", err
	}
	return false, nil
}

func (e *Engine) arrayKeyExists(ctx context.Context, ec *ExecutionContext, name string, storage Storage, userID string) (bool, error) {
	if name == responsesName && storage == StorageMemory {
		return len(ec.Run.Responses()) > 0, nil
	}
	return e.keyExists(ctx, ec, name, storage, userID)
}

// writePersistent saves (value non-empty) or deletes (value "") a *x/**x
// variable. A refused write leaves this run seeing the previous value.
func (e *Engine) writePersistent(ctx context.Context, ec *ExecutionContext, storage Storage, name, userID, value string) {
	known, accepted := false, false
	if ec.Store != nil {
		storeUser := ""
		if storage == StorageDBUser {
			storeUser = userID
		}
		ok, err := ec.Store.Save(ctx, name, value, storeUser)
		if err != nil {
			e.logError("Error saving AST scoped variable", map[string]any{
				"channelID": ec.BroadcasterID, "userId": storeUser, "variableName": name, "error": err.Error()})
			ok = false
		}
		known, accepted = true, ok
	}
	if (known && !accepted) || (ec.UserPlan == PlanFree && !(known && accepted)) {
		return
	}
	cache, key := ec.CommandVariables, name
	if storage == StorageDBUser {
		cache, key = ec.UserCommandVariables, ec.cacheKey(name, userID)
	}
	if value != "" {
		cache[key] = value
	} else {
		delete(cache, key)
	}
}

func (e *Engine) saveValue(ctx context.Context, ec *ExecutionContext, name string, storage Storage, value, userID string) error {
	stripped := stripVarPrefix(name, storage)
	switch storage {
	case StorageMemory:
		ec.Variables[stripped] = value
	case StorageCache, StorageCacheUser:
		return e.cacheSet(ctx, ec, ec.cacheKey(stripped, userID), value)
	case StorageDB, StorageDBUser:
		e.writePersistent(ctx, ec, storage, stripped, userID, value)
	}
	return nil
}

func (e *Engine) deleteValue(ctx context.Context, ec *ExecutionContext, name string, storage Storage, acc *Accessor, userID string) error {
	stripped := stripVarPrefix(name, storage)
	switch storage {
	case StorageMemory:
		if acc == nil || acc.Type == AccessClear {
			delete(ec.Variables, stripped)
			delete(ec.Arrays, stripped)
			return nil
		}
		if acc.Type == AccessRemove {
			var arr []Value
			if current, ok := ec.Variables[stripped]; ok && truthy(current) {
				if parsed, ok := ParseJSON(JSString(current)); ok {
					arr, _ = parsed.([]Value)
				}
			}
			iv, _, err := e.eval(ctx, acc.Index, ec)
			if err != nil {
				return err
			}
			if idx := resolveArrayIndex(iv, len(arr)); idx >= 0 {
				arr = append(arr[:idx:idx], arr[idx+1:]...)
				ec.Variables[stripped] = StringifyJSON(arr)
			}
		}
	case StorageCache, StorageCacheUser:
		key := ec.cacheKey(stripped, userID)
		if acc == nil || acc.Type == AccessClear {
			return e.cacheDel(ctx, ec, key)
		}
		if acc.Type == AccessRemove {
			iv, _, err := e.eval(ctx, acc.Index, ec)
			if err != nil {
				return err
			}
			current, err := e.cacheGet(ctx, ec, key)
			if err != nil || current == "" {
				return err
			}
			parsed, ok := ParseJSON(current)
			arr, isArr := parsed.([]Value)
			if !ok || !isArr {
				return nil
			}
			if idx := resolveArrayIndex(iv, len(arr)); idx >= 0 {
				arr = append(arr[:idx:idx], arr[idx+1:]...)
				return e.cacheSet(ctx, ec, key, StringifyJSON(arr))
			}
		}
	case StorageDB, StorageDBUser:
		if acc == nil {
			e.writePersistent(ctx, ec, storage, stripped, userID, "")
			return nil
		}
		if acc.Type != AccessClear && acc.Type != AccessRemove {
			return nil
		}
		current, err := e.getValue(ctx, ec, name, storage, userID)
		if err != nil || current == "" {
			return err
		}
		parsed, ok := ParseJSON(current)
		arr, isArr := parsed.([]Value)
		if !ok || !isArr {
			return nil
		}
		if acc.Type == AccessClear {
			arr = []Value{}
		} else {
			iv, _, err := e.eval(ctx, acc.Index, ec)
			if err != nil {
				return err
			}
			if idx := resolveArrayIndex(iv, len(arr)); idx >= 0 {
				arr = append(arr[:idx:idx], arr[idx+1:]...)
			}
		}
		return e.saveValue(ctx, ec, name, storage, StringifyJSON(arr), userID)
	}
	return nil
}

func (e *Engine) evalGetVar(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	userID, ok, work, err := e.resolveTarget(ctx, ec, n.Storage, n.UserSelector)
	if err != nil || !ok {
		return "", work, err
	}
	acc := n.Accessor
	if n.Name == responsesName && n.Storage == StorageMemory {
		responses := ec.Run.Responses()
		if acc == nil {
			return StringifyJSON(responses), ec, nil
		}
		switch acc.Type {
		case AccessArray:
			return StringifyJSON(responses), ec, nil
		case AccessIndex:
			iv, _, err := e.eval(ctx, acc.Index, ec)
			if err != nil {
				return nil, ec, err
			}
			if idx := resolveArrayIndex(iv, len(responses)); idx >= 0 {
				return responses[idx], ec, nil
			}
			return "", ec, nil
		case AccessRandom:
			if len(responses) == 0 {
				return "", ec, nil
			}
			return responses[e.randomIndex(len(responses))], ec, nil
		case AccessLength:
			return FormatNumber(float64(len(responses))), ec, nil
		}
		return "", ec, nil
	}
	if acc == nil {
		v, err := e.getValue(ctx, work, n.Name, n.Storage, userID)
		return v, work, err
	}
	arr, err := e.getArray(ctx, work, n.Name, n.Storage, userID)
	if err != nil {
		return nil, work, err
	}
	switch acc.Type {
	case AccessArray:
		return StringifyJSON(arr), work, nil
	case AccessIndex:
		iv, _, err := e.eval(ctx, acc.Index, work)
		if err != nil {
			return nil, work, err
		}
		if idx := resolveArrayIndex(iv, len(arr)); idx >= 0 {
			return arr[idx], work, nil
		}
		return "", work, nil
	case AccessRandom:
		if len(arr) == 0 {
			return "", work, nil
		}
		return arr[e.randomIndex(len(arr))], work, nil
	case AccessLength:
		return FormatNumber(float64(len(arr))), work, nil
	}
	return "", work, nil
}

func (e *Engine) evalSetVar(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	userID, ok, work, err := e.resolveTarget(ctx, ec, n.Storage, n.UserSelector)
	if err != nil || !ok {
		return "", work, err
	}
	value, cur, err := e.eval(ctx, n.Value, work)
	if err != nil {
		return nil, cur, err
	}
	valueText := JSString(value)
	appendValues, isList := valuesToStrings(value)
	if !isList {
		appendValues = []string{valueText}
	}
	acc := n.Accessor

	if n.Name == responsesName && n.Storage == StorageMemory {
		switch {
		case acc != nil && acc.Type == AccessAppend:
			ec.Run.appendResponses(appendValues...)
			return "", cur, ec.Run.saveResponses(ctx)
		case acc != nil && acc.Type == AccessSetIndex:
			iv, ic, err := e.eval(ctx, acc.Index, cur)
			if err != nil {
				return nil, ic, err
			}
			if idx := resolveArrayIndex(iv, len(ec.Run.Responses())); idx >= 0 {
				ec.Run.setResponse(idx, valueText)
				if err := ec.Run.saveResponses(ctx); err != nil {
					return nil, ic, err
				}
			}
			return "", ic, nil
		}
		return "", cur, nil
	}

	if acc == nil {
		return "", cur, e.saveValue(ctx, cur, n.Name, n.Storage, valueText, userID)
	}
	arr, err := e.getArray(ctx, cur, n.Name, n.Storage, userID)
	if err != nil {
		return nil, cur, err
	}
	switch acc.Type {
	case AccessAppend:
		for _, v := range appendValues {
			arr = append(arr, v)
		}
		return "", cur, e.saveValue(ctx, cur, n.Name, n.Storage, StringifyJSON(arr), userID)
	case AccessSetIndex:
		iv, ic, err := e.eval(ctx, acc.Index, cur)
		if err != nil {
			return nil, ic, err
		}
		if idx := resolveArrayIndex(iv, len(arr)); idx >= 0 {
			arr[idx] = valueText
			return "", ic, e.saveValue(ctx, ic, n.Name, n.Storage, StringifyJSON(arr), userID)
		}
		return "", ic, nil
	}
	return "", cur, nil
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (e *Engine) evalExists(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	userID, ok, work, err := e.resolveTarget(ctx, ec, n.Storage, n.UserSelector)
	if err != nil {
		return nil, work, err
	}
	if !ok {
		return "false", work, nil
	}
	acc := n.Accessor
	if n.Name == responsesName && n.Storage == StorageMemory {
		count := len(ec.Run.Responses())
		if acc == nil {
			return boolText(count > 0), ec, nil
		}
		switch acc.Type {
		case AccessArray, AccessRandom:
			return boolText(count > 0), ec, nil
		case AccessIndex:
			iv, ic, err := e.eval(ctx, acc.Index, ec)
			if err != nil {
				return nil, ic, err
			}
			return boolText(resolveArrayIndex(iv, count) >= 0), ic, nil
		case AccessLength:
			return "true", ec, nil
		}
		return "false", ec, nil
	}
	if acc == nil {
		exists, err := e.keyExists(ctx, work, n.Name, n.Storage, userID)
		if err != nil {
			return nil, work, err
		}
		return boolText(exists), work, nil
	}
	exists, err := e.arrayKeyExists(ctx, work, n.Name, n.Storage, userID)
	if err != nil {
		return nil, work, err
	}
	switch acc.Type {
	case AccessArray, AccessLength:
		return boolText(exists), work, nil
	case AccessIndex:
		if !exists {
			return "false", work, nil
		}
		arr, err := e.getArray(ctx, work, n.Name, n.Storage, userID)
		if err != nil {
			return nil, work, err
		}
		iv, ic, err := e.eval(ctx, acc.Index, work)
		if err != nil {
			return nil, ic, err
		}
		return boolText(resolveArrayIndex(iv, len(arr)) >= 0), ic, nil
	case AccessRandom:
		if !exists {
			return "false", work, nil
		}
		arr, err := e.getArray(ctx, work, n.Name, n.Storage, userID)
		if err != nil {
			return nil, work, err
		}
		return boolText(len(arr) > 0), work, nil
	}
	return "false", work, nil
}

func (e *Engine) evalDeleteVar(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	userID, ok, work, err := e.resolveTarget(ctx, ec, n.Storage, n.UserSelector)
	if err != nil || !ok {
		return "", work, err
	}
	return "", work, e.deleteValue(ctx, work, n.Name, n.Storage, n.Accessor, userID)
}
