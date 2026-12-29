package market

import (
	"regexp"
	"strings"
)

var stockCodePattern = regexp.MustCompile(`(?:^|[^0-9])([036]\d{5}|[489]\d{5})(?:$|[^0-9])`)

// ExtractCode 从自然语言文本中提取首个符合沪深北交易所号段规则的 6 位 A 股代码。
func ExtractCode(text string) string {
	matches := stockCodePattern.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		code := m[1]
		if isLikelyAShareCode(code) {
			return code
		}
	}
	return ""
}

func isLikelyAShareCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	switch {
	case strings.HasPrefix(code, "000"), strings.HasPrefix(code, "001"), strings.HasPrefix(code, "002"), strings.HasPrefix(code, "003"):
		return true
	case strings.HasPrefix(code, "300"), strings.HasPrefix(code, "301"):
		return true
	case strings.HasPrefix(code, "600"), strings.HasPrefix(code, "601"), strings.HasPrefix(code, "603"), strings.HasPrefix(code, "605"):
		return true
	case strings.HasPrefix(code, "688"), strings.HasPrefix(code, "689"):
		return true
	case strings.HasPrefix(code, "430"), strings.HasPrefix(code, "83"), strings.HasPrefix(code, "87"), strings.HasPrefix(code, "920"):
		return true
	default:
		return false
	}
}
