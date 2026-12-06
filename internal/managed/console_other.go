//go:build !windows

package managed

func enableTerminalOutput() (func(), error) {
	return func() {}, nil
}
