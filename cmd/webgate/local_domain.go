package main

import (
	"fmt"
	"log"
	"net"
	"os"

	"github.com/Gu1llaum-3/sshm/internal/infra"
)

func setupLocalDomain(port string, defaultOrigin bool, platform string) (string, net.Listener, error) {
	mode := os.Getenv("SSHM_WEB_LOCAL_DOMAIN")
	if mode == "0" {
		return "", nil, nil
	}
	explicit := mode != ""
	if explicit && (mode != infra.LocalDomain || port == "80") {
		return "", nil, fmt.Errorf("로컬 도메인 설정에는 %s와 80 이외의 SSHM_WEB_PORT를 사용하세요", infra.LocalDomain)
	}
	if !explicit && (!defaultOrigin || (platform != "darwin" && port != "8788") || !infra.LocalDomainMapped(infra.HostsPath())) {
		return "", nil, nil
	}
	if platform == "darwin" {
		return "http://" + net.JoinHostPort(infra.LocalDomain, port), nil, nil
	}
	listener, err := net.Listen("tcp", "127.0.0.1:80")
	if err != nil {
		err = fmt.Errorf("로컬 도메인 포트 열기: %w", err)
		if explicit {
			return "", nil, err
		}
		log.Print(err)
		return "", nil, nil
	}
	return "http://" + infra.LocalDomain, listener, nil
}
