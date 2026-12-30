package local

import (
	"testing"

	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/host/hosttest"
)

func TestHost(t *testing.T) {
	hosttest.Run(t, func(*testing.T) host.Host { return New() })
}
