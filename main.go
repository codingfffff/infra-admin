package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/Gu1llaum-3/sshm/cmd"
)

func main() {
	name := strings.ToLower(filepath.Base(os.Args[0]))
	if strings.TrimSuffix(name, ".exe") == "infra-admin" {
		cmd.ExecuteInfraAdmin()
		return
	}
	cmd.Execute()
}
