//go:build !unix

package extract

import "errors"

func freeBytes(string) (uint64, error) { return 0, errors.ErrUnsupported }
