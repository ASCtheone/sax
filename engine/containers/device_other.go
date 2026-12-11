//go:build !linux

package containers

import "errors"

func deviceNumbers(string) (int64, int64, error) {
	return 0, 0, errors.New("block devices need Linux")
}
