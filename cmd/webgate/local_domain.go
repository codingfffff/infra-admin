package main

import (
	"fmt"
	"log"
	"net"
	"os"
	"runtime"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

const macDomainPlist = "/Library/LaunchDaemons/com.infra-console.local-domain.plist"

func setupLocalDomain(port string, defaultOrigin bool) (bool, net.Listener, error) {
	mode := os.Getenv("SSHM_WEB_LOCAL_DOMAIN")
	if mode == "0" {
		return false, nil, nil
	}
	explicit := mode != ""
	if explicit && (mode != infra.LocalDomain || port == "80") {
		return false, nil, fmt.Errorf("로컬 도메인 설정에는 %s와 80 이외의 SSHM_WEB_PORT를 사용하세요", infra.LocalDomain)
	}
	if !explicit && (!defaultOrigin || port != "8788" || !infra.LocalDomainMapped(infra.HostsPath())) {
		return false, nil, nil
	}
	if runtime.GOOS == "darwin" {
		// The installed launchd socket forwards loopback port 80 to the unprivileged web server.
		if info, err := os.Stat(macDomainPlist); err == nil && info.Mode().IsRegular() && port == "8788" {
			return true, nil, nil
		}
		err := fmt.Errorf("macOS 로컬 도메인에는 bash ./scripts/install-macos.sh로 설치한 연결 서비스와 8788 포트가 필요합니다")
		if explicit {
			return false, nil, err
		}
		log.Print(err)
		return false, nil, nil
	}
	listener, err := net.Listen("tcp", "127.0.0.1:80")
	if err != nil {
		err = fmt.Errorf("로컬 도메인 포트 열기: %w", err)
		if explicit {
			return false, nil, err
		}
		log.Print(err)
		return false, nil, nil
	}
	return true, listener, nil
}
