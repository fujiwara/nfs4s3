package nfs4s3

import (
	"fmt"
	"strconv"
	"strings"
)

// Size is a number of bytes that is given on the command line with an
// optional unit, such as 64MiB or 1G. All units are powers of 1024.
type Size int64

var sizeUnits = []struct {
	suffix string
	factor int64
}{
	{"kib", 1 << 10}, {"mib", 1 << 20}, {"gib", 1 << 30}, {"tib", 1 << 40}, {"pib", 1 << 50},
	{"kb", 1 << 10}, {"mb", 1 << 20}, {"gb", 1 << 30}, {"tb", 1 << 40}, {"pb", 1 << 50},
	{"k", 1 << 10}, {"m", 1 << 20}, {"g", 1 << 30}, {"t", 1 << 40}, {"p", 1 << 50},
	{"b", 1},
}

// UnmarshalText parses a size.
func (s *Size) UnmarshalText(text []byte) error {
	str := strings.ToLower(strings.TrimSpace(string(text)))
	factor := int64(1)
	for _, u := range sizeUnits {
		if before, ok := strings.CutSuffix(str, u.suffix); ok {
			str, factor = strings.TrimSpace(before), u.factor
			break
		}
	}
	n, err := strconv.ParseInt(str, 10, 64)
	if err != nil || n < 0 || n > (1<<62)/factor {
		return fmt.Errorf("invalid size %q", text)
	}
	*s = Size(n * factor)
	return nil
}
