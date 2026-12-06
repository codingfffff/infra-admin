package infra

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/term"
)

func PromptPassword(label string) ([]byte, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil, errors.New("비밀번호를 입력할 수 있는 터미널에서 실행하세요")
	}
	fmt.Fprintf(os.Stderr, "%s: ", label)
	value, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return value, err
}
