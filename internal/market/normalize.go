package market

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

func parseFloat(s string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func anyToInt(v any) int {
	return int(anyToFloat(v))
}

func anyToClockString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x <= 0 {
			return ""
		}
		return fmt.Sprintf("%06d", int64(x))
	case int:
		if x <= 0 {
			return ""
		}
		return fmt.Sprintf("%06d", x)
	default:
		return ""
	}
}

func formatCompactClock(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == 5 {
		s = "0" + s
	}
	if len(s) == 6 {
		return s[:2] + ":" + s[2:4] + ":" + s[4:6]
	}
	return s
}

func anyToFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case string:
		if x == "-" || x == "" {
			return 0
		}
		return parseFloat(x)
	default:
		return 0
	}
}

func quoteUnix(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	if value >= 1_000_000_000_000 {
		return time.UnixMilli(value)
	}
	return time.Unix(value, 0)
}
