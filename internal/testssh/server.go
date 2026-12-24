package testssh

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Status is what every test server prints for a script sent to sh.
const Status = `@system
PRETTY_NAME="Ubuntu 24.04.1 LTS"
Linux 6.8.0-45-generic x86_64
@uptime
93784.12 180000.00
@load
0.52 1.25 0.90 2/345 6789
@cpu
4
cpu  1000 0 500 8000 500 0 0 0 0 0
cpu  1060 0 540 8290 510 0 0 0 0 0
@memory
MemTotal:       8000000 kB
MemFree:         500000 kB
MemAvailable:   6000000 kB
SwapTotal:            0 kB
SwapFree:             0 kB
@disk
Filesystem     1024-blocks     Used Available Capacity Mounted on
tmpfs               800000     1000    799000       1% /run
/dev/loop3           65000    65000         0     100% /snap/core/1
/dev/sda1         41000000 20000000  21000000      49% /
/dev/sdb1        100000000 91000000   4000000      96% /var/lib/my data
/dev/sdb1        100000000 91000000   4000000      96% /mnt/again
nas:/export       50000000 10000000  40000000      20% /srv/nas
`

func Key(t *testing.T) (ssh.Signer, ed25519.PrivateKey) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return signer, private
}

func StartPassword(t *testing.T, username, password string) (ssh.PublicKey, string, int) {
	t.Helper()
	return start(t, &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, supplied []byte) (*ssh.Permissions, error) {
			if meta.User() != username || subtle.ConstantTimeCompare([]byte(password), supplied) != 1 {
				return nil, errors.New("unauthorized")
			}
			return nil, nil
		},
	})
}

func StartKey(t *testing.T, username string, allowed ssh.PublicKey) (ssh.PublicKey, string, int) {
	t.Helper()
	return start(t, &ssh.ServerConfig{
		PublicKeyCallback: func(meta ssh.ConnMetadata, offered ssh.PublicKey) (*ssh.Permissions, error) {
			if meta.User() != username || !bytes.Equal(offered.Marshal(), allowed.Marshal()) {
				return nil, errors.New("unauthorized")
			}
			return nil, nil
		},
	})
}

func start(t *testing.T, config *ssh.ServerConfig) (ssh.PublicKey, string, int) {
	t.Helper()
	host, _ := Key(t)
	config.AddHostKey(host)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn, config)
		}
	}()
	address, portText, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	return host.PublicKey(), address, port
}

func serve(conn net.Conn, config *ssh.ServerConfig) {
	defer conn.Close()
	secure, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	defer secure.Close()
	go ssh.DiscardRequests(requests)
	for channel := range channels {
		if channel.ChannelType() == "direct-tcpip" {
			var target struct {
				Host       string
				Port       uint32
				Origin     string
				OriginPort uint32
			}
			if ssh.Unmarshal(channel.ExtraData(), &target) != nil || target.Host != "127.0.0.1" {
				_ = channel.Reject(ssh.Prohibited, "unexpected destination")
				continue
			}
			if target.Port != 5432 { // Every other port is forwarded for real, as a jump host does.
				remote, err := net.Dial("tcp", net.JoinHostPort(target.Host, strconv.Itoa(int(target.Port))))
				if err != nil {
					_ = channel.Reject(ssh.ConnectionFailed, "connection refused")
					continue
				}
				stream, requests, err := channel.Accept()
				if err != nil {
					_ = remote.Close()
					continue
				}
				go ssh.DiscardRequests(requests)
				go func() { defer stream.Close(); _, _ = io.Copy(stream, remote) }()
				go func() { defer remote.Close(); _, _ = io.Copy(remote, stream) }()
				continue
			}
			stream, requests, e := channel.Accept()
			if e == nil {
				go ssh.DiscardRequests(requests)
				go func() { defer stream.Close(); _, _ = io.Copy(stream, stream) }()
			}
			continue
		}
		if channel.ChannelType() != "session" {
			_ = channel.Reject(ssh.UnknownChannelType, "session only")
			continue
		}
		session, requests, err := channel.Accept()
		if err == nil {
			go handle(session, requests)
		}
	}
}

func handle(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer channel.Close()
	for req := range requests {
		switch req.Type {
		case "pty-req", "window-change":
			_ = req.Reply(true, nil)
		case "exec":
			var command struct{ Value string }
			ok := ssh.Unmarshal(req.Payload, &command) == nil && (command.Value == "hostname" || command.Value == "sh")
			_ = req.Reply(ok, nil)
			if ok && command.Value == "sh" {
				_, _ = io.WriteString(channel, Status)
			} else if ok {
				respond(channel)
			}
			return
		case "subsystem":
			var subsystem struct{ Name string }
			ok := ssh.Unmarshal(req.Payload, &subsystem) == nil && subsystem.Name == "sftp"
			_ = req.Reply(ok, nil)
			if ok {
				go ssh.DiscardRequests(requests)
				if server, err := sftp.NewServer(channel); err == nil { // on this computer's own files
					_ = server.Serve()
				}
			}
			return
		case "shell":
			_ = req.Reply(true, nil)
			go ssh.DiscardRequests(requests)
			line, err := bufio.NewReader(channel).ReadString('\n')
			if err == nil && strings.TrimSpace(line) == "hostname" {
				respond(channel)
			}
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

func respond(channel ssh.Channel) {
	_, _ = io.WriteString(channel, "test-vm\n")
	_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
}
