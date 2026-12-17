// Package doc provides shared, dependency-free helpers for reading decoded
// BSON documents and limiting native UTF-8 strings.
//
// Get walks nested documents without panicking on missing or nil values and
// preserves every concrete value (including bson.ObjectID, bson.DateTime,
// time.Time, bson.Decimal128 and containers) without formatting or coercion.
// The typed accessors return safe zero values when a path is missing, nil or
// has an incompatible type. They only convert scalar values:
//
//   - String accepts string and string-kinded values. It never formats numbers,
//     booleans, times, ObjectIDs, decimals or containers.
//   - Float accepts Go numeric primitives (integers, unsigned integers and
//     floats) and bson.Decimal128. It does not convert strings, booleans,
//     bson.DateTime or containers.
//   - Int accepts Go integer primitives, exact integral floats, and
//     bson.Decimal128 values that are exact integers representable as int64.
//     It returns 0 instead of truncating fractions, overflowing or converting
//     NaN/Infinity. It does not convert strings, booleans, bson.DateTime or
//     containers.
//   - Bool accepts only bool.
//   - Time accepts time.Time (and *time.Time) and bson.DateTime. It returns the
//     zero time for missing values and does not parse strings or numbers.
//   - Map returns a bson.M for bson.M, bson.D, map[string]any and any map with
//     string-kinded keys. bson.D is converted shallowly to bson.M; values inside
//     it are preserved. Other types, including arrays and byte slices, are not
//     converted to maps.
//   - Array returns a bson.A for bson.A and any non-byte slice or array. Typed
//     slices/arrays are copied into a new bson.A; bson.A and []any are returned
//     as is. bson.D, byte slices/arrays ([]byte) and other types are not
//     converted to arrays.
//
// LimitRunes and LimitBytes operate on native Go UTF-8 strings (no UTF-16
// surrogate emulation). Malformed bytes are decoded as one-byte RuneError
// values, matching Go's range/utf8.DecodeRuneInString behavior.
package doc
