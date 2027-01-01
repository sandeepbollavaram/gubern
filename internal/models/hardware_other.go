//go:build !windows && !linux

package models

import "errors"

func memory() (total, free uint64, source string, err error) {
	return 0, 0, "", errors.New("memory isn't measured on this OS yet")
}
