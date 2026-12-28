package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const defaultThreads = 4

type streamConfig struct {
	threads, chunkMiB, maxPrefetchMiB int
}

func defaults() streamConfig {
	return streamConfig{threads: defaultThreads, chunkMiB: 16, maxPrefetchMiB: 512}
}

func loadConfig(path string) (streamConfig, error) {
	cfg := defaults()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for line := 1; scanner.Scan(); line++ {
		text, _, _ := strings.Cut(strings.TrimPrefix(scanner.Text(), "\ufeff"), "#")
		if strings.TrimSpace(text) == "" {
			continue
		}
		key, value, _ := strings.Cut(text, "=")
		key = strings.TrimSpace(key)
		var field *int
		var maximum int
		switch key {
		case "threads":
			field, maximum = &cfg.threads, 16
		case "chunk-size-mib":
			field, maximum = &cfg.chunkMiB, 64
		case "max-prefetch-mib":
			field, maximum = &cfg.maxPrefetchMiB, 512
		default:
			return cfg, fmt.Errorf("accelerator.conf 第 %d 行：未知配置项 %q", line, key)
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 1 || n > maximum {
			return cfg, fmt.Errorf("accelerator.conf 第 %d 行：%s 必须是 1 到 %d 的整数", line, key, maximum)
		}
		*field = n
	}
	return cfg, scanner.Err()
}

// mpv owns the long-term cache. Limit speculative data to a quarter of it.
func (cfg streamConfig) prefetchWindow(header string) int64 {
	ceiling := int64(min(cfg.threads*cfg.chunkMiB, cfg.maxPrefetchMiB)) * mib
	limit, err := strconv.ParseInt(header, 10, 64)
	if err != nil || limit < 0 {
		return ceiling
	}
	if limit == 0 {
		return 0
	}
	return min(ceiling, max(1, limit/4))
}
