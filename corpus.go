package main

import (
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// corpusDir 只启用已构建同版向量的全量语料，缺少全量发布时继续使用样本。
func corpusDir() (string, error) {
	const full = "data/corpus-audit/full-v1"
	const sample = "data/corpus-audit/v1"
	dir := os.Getenv("GPJJ_CORPUS_DIR")
	if dir == "" {
		dir = full
		if _, err := os.Stat(filepath.Join(full, "vectors.json")); errors.Is(err, os.ErrNotExist) {
			dir = sample
		}
	}
	corpus, err := os.ReadFile(filepath.Join(dir, "corpus.jsonl"))
	if errors.Is(err, os.ErrNotExist) && dir != full {
		return dir, nil
	}
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "vectors.json"))
	if err != nil {
		return "", fmt.Errorf("全量语料缺少向量发布清单，请先构建索引: %w", err)
	}
	var manifest struct {
		CorpusSHA256 string `json:"corpus_sha256"`
		ExtraSHA256  string `json:"extra_sha256"`
		Matrix       string `json:"matrix"`
		Bytes        int64  `json:"bytes"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return "", err
	}
	sum := sha256.Sum256(corpus)
	if hex.EncodeToString(sum[:]) != manifest.CorpusSHA256 || filepath.Base(manifest.Matrix) != manifest.Matrix || manifest.Matrix == "" {
		return "", errors.New("向量清单与当前全量语料不一致")
	}
	if extraBytes, err := os.ReadFile("data/knowledge-extra/passages.jsonl"); err == nil {
		extraSum := sha256.Sum256(extraBytes)
		if hex.EncodeToString(extraSum[:]) != manifest.ExtraSHA256 {
			return "", errors.New("扩展知识库已更新，请先运行 make index 重建向量索引")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	} else if manifest.ExtraSHA256 != "" {
		return "", errors.New("向量清单包含已移除的扩展知识库，请先运行 make index 重建向量索引")
	}
	info, err := os.Stat(filepath.Join("data/semantic-v1", manifest.Matrix))
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || manifest.Bytes <= 0 || info.Size() != manifest.Bytes {
		return "", errors.New("本地向量矩阵未完整构建")
	}
	return dir, nil
}
