package managed

import (
	"os"

	"golang.org/x/sys/windows"
)

func enableTerminalOutput() (func(), error) {
	handle := windows.Handle(os.Stdout.Fd())
	var old uint32
	if err := windows.GetConsoleMode(handle, &old); err != nil {
		return nil, err
	}
	mode := old | windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING
	if err := windows.SetConsoleMode(handle, mode); err != nil {
		return nil, err
	}
	return func() { _ = windows.SetConsoleMode(handle, old) }, nil
}
