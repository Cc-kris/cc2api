// Package billingredisfixture runs billing Lua on an unstarted miniredis keyspace.
// It is for tests only and supports just the commands used by in-flight billing.
package billingredisfixture

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	lua "github.com/yuin/gopher-lua"
)

type Options struct {
	// Scripts optionally restrict EVAL to these production scripts.
	Scripts []*redis.Script
	// Unavailable injects an EVALSHA failure before Lua can run.
	Unavailable bool
	// AllowWrongType lets corruption tests assert on the Redis error themselves.
	AllowWrongType bool
}

type Fixture struct {
	t              testing.TB
	mu             sync.Mutex // protects the whole command or script, not just its primitives
	data           *miniredis.Miniredis
	allowed        map[string]bool
	unavailable    bool
	allowWrongType bool
	attempts       int
}

func New(t testing.TB, opts Options) (*Fixture, *redis.Client) {
	t.Helper()
	f := &Fixture{t: t, data: miniredis.NewMiniRedis(), unavailable: opts.Unavailable, allowWrongType: opts.AllowWrongType}
	if len(opts.Scripts) > 0 {
		f.allowed = make(map[string]bool, len(opts.Scripts))
		for _, script := range opts.Scripts {
			f.allowed[script.Hash()] = true
		}
	}
	client := redis.NewClient(&redis.Options{Addr: "billing-redis-fixture.invalid:6379", MaxRetries: -1})
	client.AddHook(f)
	t.Cleanup(func() { _ = client.Close() })
	return f, client
}

// Keyspace is for seeding and inspecting state between Redis operations only.
func (f *Fixture) Keyspace() *miniredis.Miniredis { return f.data }

func (f *Fixture) FailedAttempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts
}

func (f *Fixture) reject(err error) error {
	if !f.allowWrongType || !errors.Is(err, miniredis.ErrWrongType) {
		// Billing can fail open after a Redis error; surface fixture mismatches
		// even if the application under test considers the request successful.
		f.t.Errorf("billing Redis fixture: %v", err)
	}
	return err
}

func (f *Fixture) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) {
		return nil, f.reject(errors.New("refuses to dial"))
	}
}

func (f *Fixture) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error {
		return f.reject(errors.New("does not support pipelines"))
	}
}

type missingScript struct{}

func (missingScript) Error() string { return "NOSCRIPT No matching script" }
func (missingScript) RedisError()   {}

func (f *Fixture) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		switch cmd.Name() {
		case "evalsha":
			if f.unavailable {
				f.attempts++
				return errors.New("billing Redis fixture connection refused")
			}
			return missingScript{} // go-redis then sends the original script text
		case "eval":
			reply, ok := cmd.(*redis.Cmd)
			if !ok || f.unavailable {
				return f.reject(errors.New("unexpected EVAL"))
			}
			value, err := f.eval(ctx, cmd.Args()[1:])
			if err != nil {
				return f.reject(err)
			}
			reply.SetVal(value)
			return nil
		case "get", "set", "zcard":
		default:
			return f.reject(fmt.Errorf("unsupported client command %q", cmd.Name()))
		}
		if f.unavailable {
			return f.reject(fmt.Errorf("unexpected %s during outage", cmd.Name()))
		}
		value, err := f.command(cmd.Name(), stringsOf(cmd.Args()[1:]))
		if err != nil {
			return f.reject(err)
		}
		if value == nil {
			return redis.Nil
		}
		if reply, ok := cmd.(interface{ SetVal(string) }); ok {
			if s, ok := value.(string); ok {
				reply.SetVal(s)
				return nil
			}
		}
		if reply, ok := cmd.(*redis.IntCmd); ok {
			if n, ok := value.(int64); ok {
				reply.SetVal(n)
				return nil
			}
		}
		return f.reject(fmt.Errorf("unsupported %s reply %T for %T", cmd.Name(), value, cmd))
	}
}

func stringsOf(values []any) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = fmt.Sprint(v)
	}
	return out
}

func (f *Fixture) eval(ctx context.Context, args []any) (any, error) {
	if len(args) < 3 {
		return nil, errors.New("EVAL requires source, key count and keys")
	}
	source, sourceOK := args[0].(string)
	n, countOK := args[1].(int)
	if !sourceOK || !countOK || n < 1 || n > 2 || n > len(args)-2 {
		return nil, errors.New("invalid EVAL key count or source")
	}
	if len(f.allowed) > 0 && !f.allowed[redis.NewScript(source).Hash()] {
		return nil, errors.New("script not in the supplied billing allowlist")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	l := lua.NewState(lua.Options{SkipOpenLibs: true})
	defer l.Close()
	l.SetContext(ctx)
	l.Push(l.NewFunction(lua.OpenBase))
	l.Call(0, 0)
	// The script environment does not expose base's loaders or _G.
	env := l.NewTable()
	for _, name := range []string{"tonumber", "tostring", "unpack"} {
		env.RawSetString(name, l.GetGlobal(name))
	}
	keys := stringsOf(args[2 : 2+n])
	for name, values := range map[string][]string{"KEYS": keys, "ARGV": stringsOf(args[2+n:])} {
		table := l.NewTable()
		for _, arg := range values {
			table.Append(lua.LString(arg))
		}
		env.RawSetString(name, table)
	}
	var callErr error
	api := l.NewTable()
	api.RawSetString("call", l.NewFunction(func(l *lua.LState) int {
		name, key := strings.ToLower(l.CheckString(1)), l.CheckString(2)
		if key != keys[0] && (len(keys) == 1 || key != keys[1]) {
			l.RaiseError("redis.call used an undeclared key")
			return 0
		}
		argv := make([]string, l.GetTop()-1)
		for i := range argv {
			argv[i] = l.CheckString(i + 2)
		}
		value, err := f.command(name, argv)
		if err != nil {
			callErr = fmt.Errorf("redis.call %s: %w", name, err)
			l.RaiseError("%v", callErr)
			return 0
		}
		switch value := value.(type) {
		case nil:
			l.Push(lua.LFalse)
		case string:
			l.Push(lua.LString(value))
		case int64:
			l.Push(lua.LNumber(value))
		case []string:
			table := l.NewTable()
			for _, s := range value {
				table.Append(lua.LString(s))
			}
			l.Push(table)
		default:
			l.RaiseError("unsupported redis.call return type %T", value)
			return 0
		}
		return 1
	}))
	env.RawSetString("redis", api)
	fn, err := l.LoadString(source)
	if err != nil {
		return nil, err
	}
	l.SetFEnv(fn, env)
	if err := l.CallByParam(lua.P{Fn: fn, NRet: 1, Protect: true}); err != nil {
		if callErr != nil {
			return nil, callErr
		}
		return nil, err
	}
	v := l.Get(-1)
	if array, ok := v.(*lua.LTable); ok {
		out := make([]any, array.Len())
		for i := range out {
			out[i], err = scalarReply(array.RawGetInt(i + 1))
			if err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return scalarReply(v)
}

func scalarReply(v lua.LValue) (any, error) {
	switch v := v.(type) {
	case lua.LNumber:
		return int64(v), nil
	case lua.LString:
		return string(v), nil
	default:
		return nil, fmt.Errorf("unsupported billing script reply %s", v.Type())
	}
}

func expires(raw string, millis bool) (time.Duration, error) {
	unit := time.Second
	if millis {
		unit = time.Millisecond
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 || n > int64((1<<63-1)/unit) {
		return 0, errors.New("invalid expiry")
	}
	return time.Duration(n) * unit, nil
}

func changed(ok bool) int64 {
	if ok {
		return 1
	}
	return 0
}

func (f *Fixture) command(name string, args []string) (any, error) {
	if len(args) == 0 {
		return nil, errors.New("missing key")
	}
	db, key := f.data, args[0]
	args = args[1:]
	switch name {
	case "get", "zcard", "hvals", "pttl":
		if len(args) != 0 {
			break
		}
		switch name {
		case "get":
			value, err := db.Get(key)
			if errors.Is(err, miniredis.ErrKeyNotFound) {
				return nil, nil
			}
			return value, err
		case "zcard":
			members, err := db.ZMembers(key)
			return int64(len(members)), emptyKeyOK(err)
		case "hvals":
			fields, err := db.HKeys(key)
			values := make([]string, len(fields))
			for i, field := range fields {
				values[i] = db.HGet(key, field)
			}
			return values, emptyKeyOK(err)
		case "pttl":
			if !db.Exists(key) {
				return int64(-2), nil
			}
			if ttl := db.TTL(key); ttl > 0 {
				return ttl.Milliseconds(), nil
			}
			return int64(-1), nil
		}
	case "set":
		var ttl time.Duration
		if len(args) == 3 && (args[1] == "ex" || args[1] == "px") {
			var err error
			ttl, err = expires(args[2], args[1] == "px")
			if err != nil {
				return nil, err
			}
		} else if len(args) != 1 {
			break
		}
		db.Del(key) // Redis SET can overwrite other types, unlike direct miniredis Set.
		if err := db.Set(key, args[0]); err != nil {
			return nil, err
		}
		if ttl > 0 {
			db.SetTTL(key, ttl)
		}
		return "OK", nil
	case "expire", "pexpire":
		if len(args) != 1 {
			break
		}
		ttl, err := expires(args[0], name == "pexpire")
		if err != nil || !db.Exists(key) {
			return int64(0), err
		}
		db.SetTTL(key, ttl)
		return int64(1), nil
	case "zscore":
		if len(args) != 1 {
			break
		}
		scores, err := db.SortedSet(key)
		score, ok := scores[args[0]]
		if !ok {
			return nil, emptyKeyOK(err)
		}
		return strconv.FormatFloat(score, 'g', -1, 64), err
	case "zrangebyscore", "zremrangebyscore":
		if len(args) != 2 || args[0] != "-inf" {
			break
		}
		return f.scoreRange(key, args[1], name == "zremrangebyscore")
	case "zadd":
		if len(args) == 3 && args[0] == "XX" {
			old, err := f.command("zscore", []string{key, args[2]})
			if err != nil || old == nil {
				return int64(0), err
			}
			args = args[1:]
		} else if len(args) != 2 {
			break
		}
		score, err := strconv.ParseFloat(args[0], 64)
		if err != nil {
			return nil, err
		}
		added, err := db.ZAdd(key, score, args[1])
		return changed(added), err
	case "zrem":
		if len(args) != 1 {
			break
		}
		removed, err := db.ZRem(key, args[0])
		return changed(removed), emptyKeyOK(err)
	case "hset", "hdel":
		if name == "hset" && len(args) != 2 || name == "hdel" && len(args) < 1 {
			break
		}
		return f.hashWrite(key, args, name == "hset")
	}
	return nil, fmt.Errorf("unsupported Redis command or argument shape: %s (%d args)", name, len(args))
}

func emptyKeyOK(err error) error {
	if errors.Is(err, miniredis.ErrKeyNotFound) {
		return nil
	}
	return err
}

func (f *Fixture) scoreRange(key, max string, remove bool) (any, error) {
	limit, err := strconv.ParseFloat(max, 64)
	if err != nil {
		return nil, err
	}
	members, err := f.data.ZMembers(key)
	if err := emptyKeyOK(err); err != nil {
		return nil, err
	}
	var matches []string
	for _, member := range members {
		score, err := f.data.ZScore(key, member)
		if err != nil {
			return nil, err
		}
		if score <= limit {
			matches = append(matches, member)
		}
	}
	if !remove {
		return matches, nil
	}
	for _, member := range matches {
		if _, err := f.data.ZRem(key, member); err != nil {
			return nil, err
		}
	}
	return int64(len(matches)), nil
}

func (f *Fixture) hashWrite(key string, args []string, set bool) (any, error) {
	fields, err := f.data.HKeys(key)
	if err := emptyKeyOK(err); err != nil {
		return nil, err
	}
	if set {
		f.data.HSet(key, args...)
		for _, field := range fields {
			if field == args[0] {
				return int64(0), nil
			}
		}
		return int64(1), nil
	}
	var removed int64
	for _, field := range fields {
		for _, target := range args {
			if field == target {
				f.data.HDel(key, field)
				removed++
				break
			}
		}
	}
	if removed > 0 && removed == int64(len(fields)) {
		f.data.Del(key) // direct HDel leaves empty hashes behind
	}
	return removed, nil
}
