package mediaoptimize

import (
	cryptorand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/media"
)

const jobDirectoryAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// stringSet is an insertion-ordered string set matching JavaScript Set
// iteration order for pendingKeys and owned variant keys.
type stringSet struct {
	items []string
	index map[string]int
}

func newStringSet(values []string) *stringSet {
	set := &stringSet{index: make(map[string]int, len(values))}
	for _, value := range values {
		set.Add(value)
	}
	return set
}

func (s *stringSet) Add(value string) {
	if s.index == nil {
		s.index = make(map[string]int)
	}
	if _, exists := s.index[value]; exists {
		return
	}
	s.index[value] = len(s.items)
	s.items = append(s.items, value)
}

func (s *stringSet) Delete(value string) {
	if s.index == nil {
		return
	}
	if _, exists := s.index[value]; !exists {
		return
	}
	delete(s.index, value)
	out := s.items[:0]
	for _, item := range s.items {
		if item != value {
			out = append(out, item)
		}
	}
	s.items = out
	for index, item := range s.items {
		s.index[item] = index
	}
}

func (s *stringSet) Contains(value string) bool {
	if s.index == nil {
		return false
	}
	_, exists := s.index[value]
	return exists
}

func (s *stringSet) Values() []string {
	out := make([]string, len(s.items))
	copy(out, s.items)
	return out
}

func randomReader(reader io.Reader) io.Reader {
	if reader != nil {
		return reader
	}
	return cryptorand.Reader
}

func randomHex(reader io.Reader, size int) (string, error) {
	if size < 0 {
		return "", errors.New("invalid random byte length")
	}
	buffer := make([]byte, size)
	if _, err := io.ReadFull(randomReader(reader), buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}

func randomAlphanumeric(reader io.Reader, size int) (string, error) {
	if size < 0 {
		return "", errors.New("invalid random string length")
	}
	buffer := make([]byte, size)
	if _, err := io.ReadFull(randomReader(reader), buffer); err != nil {
		return "", err
	}
	out := make([]byte, size)
	for index, value := range buffer {
		out[index] = jobDirectoryAlphabet[int(value)%len(jobDirectoryAlphabet)]
	}
	return string(out), nil
}

// VariantKey builds the unguessable per-attempt variant key
// <directory of s3Key>/opt/<16 random hex>-<kind>.<ext>.
func VariantKey(s3Key string, kind media.VariantKind) (string, error) {
	return variantKeyWith(s3Key, kind, nil)
}

func variantKeyWith(s3Key string, kind media.VariantKind, reader io.Reader) (string, error) {
	definition, ok := media.VariantFiles[kind]
	if !ok {
		return "", fmt.Errorf("media: unsupported variant kind %q", kind)
	}
	prefix := ""
	if index := strings.LastIndexByte(s3Key, '/'); index >= 0 {
		prefix = s3Key[:index+1]
	}
	suffix, err := randomHex(reader, 8)
	if err != nil {
		return "", err
	}
	return prefix + "opt/" + suffix + "-" + string(kind) + "." + definition.Ext, nil
}

// createJobDirectory creates a job-XXXXXX directory whose name matches
// media.PrepareWorkDirectory's crash-leftover pattern (6 alphanumeric chars).
func createJobDirectory(parent string, reader io.Reader) (string, error) {
	var lastErr error
	for attempt := 0; attempt < 100; attempt++ {
		suffix, err := randomAlphanumeric(reader, 6)
		if err != nil {
			return "", err
		}
		path := filepath.Join(parent, "job-"+suffix)
		err = os.Mkdir(path, 0o700)
		if err == nil {
			return path, nil
		}
		if errors.Is(err, os.ErrExist) {
			lastErr = err
			continue
		}
		return "", err
	}
	if lastErr == nil {
		lastErr = errors.New("could not allocate a media optimize job directory")
	}
	return "", lastErr
}

// errorText bounds a stored/logged error message to the last 2000 Unicode code
// points (native UTF-8; never UTF-16 code units) and always returns valid UTF-8.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	message := strings.ToValidUTF8(err.Error(), "\uFFFD")
	return doc.LimitRunesTail(message, maxErrorRunes)
}

func retryDelayForAttempt(attempts int) time.Duration {
	if attempts >= 2 {
		return retryDelaySecond
	}
	return retryDelayFirst
}

func stringPointer(value string) *string {
	copied := value
	return &copied
}

func copyStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	return stringPointer(*value)
}

func timePointerCopy(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return make([]string, 0)
	}
	out := make([]string, len(values))
	copy(out, values)
	return out
}

func nonNilVariantKinds(values []media.VariantKind) []media.VariantKind {
	if values == nil {
		return make([]media.VariantKind, 0)
	}
	out := make([]media.VariantKind, len(values))
	copy(out, values)
	return out
}
