package db

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxInlineBinary is the largest binary value sent to the UI in full.
const MaxInlineBinary = 1 << 20

// binaryType reports whether a driver type name stores raw bytes.
func binaryType(t string) bool {
	t = strings.ToUpper(t)
	return strings.Contains(t, "BLOB") || strings.Contains(t, "BINARY") || t == "BYTEA" || t == "GEOMETRY" || t == "BIT"
}

// NormalizeCell turns whatever a driver returned into nil, string or Bin.
func NormalizeCell(v any, dbType string) (any, int) {
	switch t := v.(type) {
	case nil:
		return nil, 4
	case []byte:
		if binaryType(dbType) && !printableUTF8(t) {
			return MakeBin(t), len(t)
		}
		if !utf8.Valid(t) {
			return MakeBin(t), len(t)
		}
		return string(t), len(t)
	case string:
		if !utf8.ValidString(t) {
			return MakeBin([]byte(t)), len(t)
		}
		return t, len(t)
	case int64:
		return strconv.FormatInt(t, 10), 8
	case int32:
		return strconv.FormatInt(int64(t), 10), 8
	case int:
		return strconv.Itoa(t), 8
	case uint64:
		return strconv.FormatUint(t, 10), 8
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64), 8
	case float32:
		return strconv.FormatFloat(float64(t), 'g', -1, 32), 8
	case bool:
		if t {
			return "true", 4
		}
		return "false", 5
	case time.Time:
		return formatTime(t, dbType), 26
	case *big.Int:
		return t.String(), 16
	case json.Number:
		return t.String(), len(t)
	case fmt.Stringer:
		s := t.String()
		return s, len(s)
	default:
		if b, err := json.Marshal(t); err == nil {
			return string(b), len(b)
		}
		s := fmt.Sprint(t)
		return s, len(s)
	}
}

// Truncated reports whether a cell is a binary value that was left out for
// being larger than MaxInlineBinary.
func Truncated(v any) bool {
	b, ok := v.(Bin)
	return ok && b.B == "" && b.N > 0
}

// MakeBin wraps bytes for the UI.
func MakeBin(b []byte) Bin {
	if len(b) > MaxInlineBinary {
		return Bin{N: len(b)}
	}
	return Bin{B: base64.StdEncoding.EncodeToString(b), N: len(b)}
}

func printableUTF8(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	return true
}

func formatTime(t time.Time, dbType string) string {
	up := strings.ToUpper(dbType)
	switch {
	case up == "DATE":
		return t.Format("2006-01-02")
	case strings.HasPrefix(up, "TIME") && !strings.HasPrefix(up, "TIMESTAMP"):
		return t.Format("15:04:05.999999")
	case strings.Contains(up, "TZ"):
		return t.Format("2006-01-02 15:04:05.999999-07:00")
	}
	return t.Format("2006-01-02 15:04:05.999999")
}

// DecodeCell reads a cell back from JSON (UI or tunnel): nil, string, or an
// object {"b": base64} for binary.
func DecodeCell(v any) any {
	switch t := v.(type) {
	case nil, string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "1"
		}
		return "0"
	case map[string]any:
		if s, ok := t["b"].(string); ok {
			n, _ := t["n"].(float64)
			return Bin{B: s, N: int(n)}
		}
	case Bin:
		return t
	}
	return fmt.Sprint(v)
}

// ParamValue turns a UI/tunnel cell into a value database/sql can bind.
func ParamValue(v any) any {
	switch t := DecodeCell(v).(type) {
	case Bin:
		b, err := base64.StdEncoding.DecodeString(t.B)
		if err != nil {
			return []byte{}
		}
		return b
	default:
		return t
	}
}
