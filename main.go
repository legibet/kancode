// KanCode is a lightweight native code editor built with Go and MyGo.
package main

import (
	"os"

	"github.com/legibet/kancode/internal/app"
	"github.com/legibet/kancode/internal/remote"
)

func main() {
	// ssh starts KanCode itself to ask the user what it needs, as a
	// password (remote.ServeAskpass).
	if status, ran := remote.RunAskpass(); ran {
		os.Exit(status)
	}
	app.Run()
}
