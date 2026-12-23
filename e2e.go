//go:build e2e

package main

// Builds tagged e2e serve mygo-automation: on $MYGO_AUTOMATION when it is
// set, otherwise on a socket of their own that `mygo-automation list`
// finds.
import _ "github.com/egoist/mygo/plugins/automation"
