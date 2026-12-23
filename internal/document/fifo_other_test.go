//go:build !unix

package document

import "errors"

func mkfifo(string) error { return errors.New("no FIFOs") }
