package retrieval

import (
	"strings"

	"stock-dojo/internal/knowledge"
)

// Evidence 表示送入模型推理窗口的单条知识参考片段及其可见正文。
type Evidence struct {
	Source knowledge.Source // 原始知识片段定位与出处信息
	Text   string           // 经截断及核验要点标注后送入模型的文本
}

// clipPassageText 限制超长单段进入提示词的字符数，尽量在完整句号处截断。
func clipPassageText(body string) string {
	// maxPassageRunes 传入模型的单条证据最大字符数
	const maxPassageRunes = 1400
	runes := []rune(body)
	if len(runes) <= maxPassageRunes {
		return body
	}
	end := maxPassageRunes
	for end > maxPassageRunes-300 && !strings.ContainsRune("。！？\n", runes[end-1]) {
		end--
	}
	return string(runes[:end])
}
