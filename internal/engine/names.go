package engine

import (
	"strings"

	"github.com/0p3nMike/p1ped/internal/coreaudio"
)

// normName lowers a Windows audio endpoint name and strips numeric
// re-enumeration prefixes like "2- " or "3- " inside parentheses so bindings
// survive USB replugs and driver updates.
func normName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexByte(s, '('); i >= 0 {
		rest := s[i+1:]
		j := 0
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
		}
		if j > 0 && j+1 < len(rest) && rest[j] == '-' && rest[j+1] == ' ' {
			s = s[:i+1] + rest[j+2:]
		}
	}
	return s
}

func resolveDevice(devs []coreaudio.Device, want string) (coreaudio.Device, bool) {
	if want == "" {
		return coreaudio.Device{}, false
	}
	nw := normName(want)
	for _, d := range devs {
		if strings.EqualFold(d.Full, want) {
			return d, true
		}
	}
	for _, d := range devs {
		if normName(d.Full) == nw {
			return d, true
		}
	}
	for _, d := range devs {
		if strings.HasPrefix(normName(d.Full), nw) {
			return d, true
		}
	}
	return coreaudio.Device{}, false
}
