package pools

import "strings"

// BoardScope 表示三日票池查询的上市板块范围。
type BoardScope string

const (
	// AllBoards 包含三日票池支持的所有上市板块。
	AllBoards BoardScope = "all"
	// MainBoards 只包含沪市主板和深市主板。
	MainBoards BoardScope = "main"
)

func (scope BoardScope) includes(code string) bool {
	if scope == AllBoards {
		return true
	}
	board := listingBoard(code)
	return board == "sh_main" || board == "sz_main"
}

// listingBoard 使用沪深北交易所的证券号段，兼容北交所历史代码。
func listingBoard(code string) string {
	if len(code) != 6 || strings.IndexFunc(code, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "unknown"
	}
	switch code[:3] {
	case "600", "601", "603", "605":
		return "sh_main"
	case "000", "001", "002", "003", "004":
		return "sz_main"
	case "688", "689":
		return "star"
	case "300", "301":
		return "chinext"
	case "430", "920":
		return "bse"
	}
	if strings.HasPrefix(code, "83") || strings.HasPrefix(code, "87") {
		return "bse"
	}
	return "unknown"
}
