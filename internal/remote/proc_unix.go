//go:build unix

package remote

import "os/exec"

func hideWindow(*exec.Cmd) {}
