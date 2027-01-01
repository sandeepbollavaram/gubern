package models

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

// memory reads /proc/meminfo (kB).
func memory() (total, free uint64, source string, err error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, "", err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		n, _ := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "kB")), 10, 64)
		switch k {
		case "MemTotal":
			total = n * 1024
		case "MemAvailable":
			free = n * 1024
		}
	}
	return total, free, "/proc/meminfo", sc.Err()
}
