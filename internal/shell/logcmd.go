package shell

import (
	"fmt"

	"deployable/internal/ui"
)

// logCmd announces a command about to run: "    prefix $ command".
func LogCmd(prefix, line string) {
	fmt.Println("    " + ui.Dim(prefix) + " " + ui.Bold(ui.Green("$")) + " " + line)
}
