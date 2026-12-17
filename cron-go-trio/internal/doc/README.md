# internal/doc

Shared helpers for loosely typed documents and JavaScript-compatible wire text. Native UTF-8 only: lengths and limits count bytes or code points, never UTF-16 units. Import as `dimacron/internal/doc`.

## Reading documents

Every accessor walks `path` (each element may be dotted: `"data.sessionID"` equals `"data", "sessionID"`) through `bson.M`, `bson.D`, `map[string]any`, `bson.Raw`, arrays (decimal index) and any `doc.Getter` (for example `queue.Job`). Typed accessors also decode `bson.RawValue` and `bson.RawArray`. Missing or mistyped values return the zero value.

| Function | Returns |
| --- | --- |
| `Get(v, path...) any` / `Lookup(v, path...) (any, bool)` | raw value; `Lookup` separates explicit null from missing |
| `String` | `string` only when the value is a string (no number conversion) |
| `Trimmed` | `TrimSpace(String(...))`, the TypeScript `normalizeValue` |
| `Int` | `int64` from any numeric type; floats truncate toward zero, saturate |
| `Float` | `float64` from any numeric type, else 0 |
| `Bool` | `bool`, else false |
| `Time` | UTC `time.Time` from `time.Time`, `bson.DateTime`, `bson.Timestamp` or ISO text |
| `Map` | `bson.M` (a `bson.D` is converted), else nil |
| `Document` | ordered `bson.D` (a map converts with sorted keys), else nil |
| `Array` | `[]any` from `[]any`, `bson.A` or a typed slice, else nil. BSON documents and ObjectIDs are never arrays |
| `Number` | JavaScript `Number(x)`: nil is 0, `""` is 0, numeric strings parse, else NaN. Ports of `Number(x \|\| 0)` call it directly |
| `Truthy(v)` | JavaScript truthiness |

`With(d, key, value) bson.D` copies `d` with one key set, keeping its position like `{...data, key: value}`. `Clone`/`CloneD` deep-copy documents and arrays. `NumberValue(f)` gives the BSON shape the Node.js driver writes for a JS number (`int32` when integral and in range, else `float64`); use it for numeric fields stored next to TypeScript writers.

## Text

- `TrimSpace(s)`: `String.prototype.trim` (JS whitespace set: includes U+FEFF, excludes U+0085).
- `LimitRunes(s, n)`: first `n` code points. `LimitBytes(s, n)`: longest prefix of at most `n` bytes that never splits a rune.
- `RuneCount(s)`, `ValidUTF8(s)` (invalid bytes become U+FFFD), `IsJSSpace(r)`.

## Wire format (JSON.stringify / JSON.parse)

- `Marshal(v) ([]byte, error)`, `MarshalString`, `MarshalIndent(v, "  ")` (= `JSON.stringify(v, null, 2)` for dry runs).
  - Raw UTF-8 output: `<`, `>`, `&`, U+2028 and U+2029 are not escaped (unlike `encoding/json`). Only `"`, `\` and C0 controls are escaped, controls as `\b \t \n \f \r` or lowercase `\u00xx`.
  - Numbers print like JavaScript (`FormatNumber`): `1e+21`, `1e-7`, `0.000001`, no `.0`; NaN/Infinity become `null`. Integers beyond 2^53 print as the double they become in JS.
  - `time.Time`/`bson.DateTime` → `toISOString()` text; `bson.ObjectID` → hex.
  - `bson.D` keeps order; maps use JS property order (array-index keys ascending, then sorted keys). Struct fields follow `json` tags.
  - Types can implement `doc.Valuer` (`JSValue() any`) like a `toJSON` method.
- `Parse(b) (any, error)` / `ParseObject(b) (bson.D, error)`: objects become ordered `bson.D` in JS property order (duplicate key: first position, last value), arrays `[]any`, numbers `float64` (overflow becomes ±Inf like JS). Escaped lone surrogates become U+FFFD.

## Numbers, time, identifiers

- `FormatNumber(float64)`, `FormatInt(int64)`, `FormatUint(uint64)`: `Number.prototype.toString()`.
- `StringToNumber(s)`: JavaScript string to number conversion (hex/octal/binary prefixes, `Infinity`, NaN for junk).
- `ISOTime(t)`: `toISOString()` (millisecond precision, UTC, ±YYYYYY years). `JSTime(t)` truncates to milliseconds in UTC, matching JS `Date` and BSON dates. `ParseISO(s)`: ISO 8601 forms `Date.parse` accepts; text without an offset is read as UTC (hosts run in UTC).
- `NewUUID()`: `crypto.randomUUID()` v4 text; `UUIDFrom(reader)` for deterministic tests; `IsUUID(s)`.

## Known differences from JavaScript

- Go strings cannot hold UTF-16 halves: lone surrogates and invalid bytes become U+FFFD.
- Go maps have no insertion order, so map output is sorted; use `bson.D` when order matters.
- `ParseISO` covers ISO 8601 only, not the legacy free-form `Date.parse` formats.
