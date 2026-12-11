package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/config"
	"github.com/Gu1llaum-3/sshm/internal/infra"
	"github.com/Gu1llaum-3/sshm/internal/managed"
	"github.com/Gu1llaum-3/sshm/internal/ui"
	"github.com/spf13/cobra"
)

func init() {
	RootCmd.AddCommand(newManagedCommand("managed"))
}

func ExecuteInfraAdmin() {
	if err := newManagedCommand("infra-admin").Execute(); err != nil {
		os.Exit(1)
	}
}

func newManagedCommand(name string) *cobra.Command {
	shortCommand := name == "infra-admin"
	loadClient := managed.Load
	if shortCommand {
		loadClient = managed.LoadLocalCLI
	}
	managedCmd := &cobra.Command{
		Use:          name + " [별칭]",
		Short:        "웹에 등록한 VM을 SSHM에서 열기",
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := loadClient()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				return connectManaged(cmd.Context(), client, args[0])
			}
			executable, err := os.Executable()
			if err != nil {
				return err
			}
			load := func() ([]config.SSHHost, error) {
				return loadManagedHosts(cmd.Context(), client)
			}
			hosts, err := load()
			if err != nil {
				return err
			}
			check := func(start bool) (managed.ConnectionReport, error) {
				return client.CheckVMs(cmd.Context(), start)
			}
			return ui.RunManagedMode(hosts, load, check, func(alias string) *exec.Cmd {
				if shortCommand {
					return exec.Command(executable, "connect", "--", alias)
				}
				return exec.Command(executable, "managed", "connect", "--", alias)
			})
		},
	}
	managedCmd.PersistentFlags().String("workspace", os.Getenv("INFRA_WORKSPACE"), "작업 공간")
	managedCmd.PersistentFlags().String("network", os.Getenv("INFRA_NETWORK"), "접속 경로 (default 또는 vpn)")
	managedCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		space, _ := cmd.Flags().GetString("workspace")
		network, _ := cmd.Flags().GetString("network")
		if network != "" && network != "default" && network != "vpn" {
			return fmt.Errorf("네트워크는 default 또는 vpn을 선택하세요")
		}
		if err := os.Setenv("INFRA_WORKSPACE", space); err != nil {
			return err
		}
		return os.Setenv("INFRA_NETWORK", network)
	}
	var username string
	loginCmd := &cobra.Command{
		Use:   "login [서버 주소]",
		Short: "SSHM Web 관리자 계정으로 로그인",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			address := managed.DefaultURL
			if len(args) == 1 {
				address = args[0]
			}
			address, err := managed.VerifyURL(address)
			if err != nil {
				return err
			}
			if _, err := signInManaged(cmd.Context(), address, username); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "로그인했습니다.")
			return nil
		},
	}
	loginCmd.Flags().StringVar(&username, "user", "admin", "SSHM Web 관리자 아이디")
	connectCmd := &cobra.Command{
		Use:   "connect <별칭>",
		Short: "등록된 정보로 SSH 연결",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := loadClient()
			if err != nil {
				return err
			}
			return connectManaged(cmd.Context(), client, args[0])
		},
	}
	hostsCmd := &cobra.Command{Use: "hosts", Short: "웹 VM 목록으로 로컬 hosts 파일 동기화"}
	for _, watch := range []bool{false, true} {
		hostsCmd.AddCommand(managedHostsCommand(watch))
	}
	forward := &cobra.Command{Use: "forward <VM별칭> <로컬포트> <VM포트>", Short: "로컬 포트를 VM 내부 서비스에 연결", Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
		client, err := loadClient()
		if err != nil {
			return err
		}
		local, e1 := strconv.Atoi(args[1])
		remote, e2 := strconv.Atoi(args[2])
		if e1 != nil || e2 != nil {
			return fmt.Errorf("포트 번호를 확인하세요")
		}
		vms, err := client.VMs(cmd.Context())
		if err != nil {
			return err
		}
		for _, vm := range vms {
			if selectedWorkspace(vm) && strings.EqualFold(vm.Alias, args[0]) {
				return client.Forward(cmd.Context(), vm.ID, local, remote)
			}
		}
		return fmt.Errorf("VM을 찾을 수 없습니다")
	}}
	managedCmd.AddCommand(forward)
	list := &cobra.Command{
		Use: "list", Short: "접근 가능한 VM의 주소와 최근 연결 상태를 JSON으로 출력", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := loadClient()
			if err != nil {
				return err
			}
			vms, err := client.VMs(cmd.Context())
			if err != nil {
				return err
			}
			report, err := client.CheckVMs(cmd.Context(), false)
			if err != nil {
				return err
			}
			type entry struct {
				Alias     string `json:"alias"`
				Address   string `json:"address"`
				Port      int    `json:"port"`
				Workspace string `json:"workspace"`
				Status    string `json:"status"`
			}
			rows := []entry{}
			for _, vm := range vms {
				if !selectedWorkspace(vm) {
					continue
				}
				status := report.VMs[vm.ID].Status
				if status == "" {
					status = "unknown"
				}
				space := vm.Workspace
				if space == "" {
					space = "기본"
				}
				rows = append(rows, entry{vm.Alias, vm.Address, vm.Port, space, status})
			}
			encoder := json.NewEncoder(cmd.OutOrStdout())
			encoder.SetIndent("", "  ")
			return encoder.Encode(rows)
		},
	}
	managedCmd.AddCommand(list)
	managedCmd.AddCommand(loginCmd, connectCmd, hostsCmd)
	return managedCmd
}

func signInManaged(ctx context.Context, address, username string) (managed.Client, error) {
	client := managed.Client{URL: address}
	password, err := infra.PromptPassword("관리자 비밀번호 (" + username + ")")
	if err != nil {
		return client, err
	}
	defer clear(password)
	if previous, err := managed.Load(); err == nil && previous.URL == address {
		client.Token = previous.Token
	}
	client, err = client.SignIn(ctx, username, password)
	if err != nil {
		return client, err
	}
	return client, client.Save()
}

func loadManagedHosts(ctx context.Context, client managed.Client) ([]config.SSHHost, error) {
	vms, err := client.VMs(ctx)
	if err != nil {
		return nil, err
	}
	hosts := make([]config.SSHHost, 0, len(vms))
	for _, vm := range vms {
		if !selectedWorkspace(vm) {
			continue
		}
		tags := append([]string{vm.Group}, vm.Tags...)
		hosts = append(hosts, config.SSHHost{
			Name: vm.Alias, Hostname: vm.Address, User: vm.Username, Port: strconv.Itoa(vm.Port), Tags: tags,
			ManagedID: vm.ID, ManagedGroup: vm.Group,
		})
	}
	return hosts, nil
}

func connectManaged(ctx context.Context, client managed.Client, alias string) error {
	vms, err := client.VMs(ctx)
	if err != nil {
		return err
	}
	for _, vm := range vms {
		if selectedWorkspace(vm) && strings.EqualFold(vm.Alias, alias) {
			return client.RunTerminal(vm.ID)
		}
	}
	return fmt.Errorf("등록된 VM을 찾을 수 없습니다: %s", alias)
}

func managedHostsCommand(watch bool) *cobra.Command {
	name := "sync"
	if watch {
		name = "watch"
	}
	var path string
	var interval time.Duration
	var pullOnly bool
	cmd := &cobra.Command{
		Use:  name,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := managed.Load()
			if err != nil {
				return err
			}
			sync := func(ctx context.Context) error {
				var changed bool
				var err error
				if pullOnly {
					entries, loadErr := client.Hosts(ctx)
					if loadErr != nil {
						return loadErr
					}
					changed, err = infra.SyncHosts(path, entries)
				} else {
					changed, err = client.SyncHosts(ctx, path)
				}
				if changed {
					fmt.Fprintln(cmd.OutOrStdout(), "hosts 파일을 갱신했습니다.")
				}
				return err
			}
			if !watch {
				return sync(cmd.Context())
			}
			if interval < time.Second {
				return errors.New("동기화 간격은 1초 이상이어야 합니다")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				if err := sync(ctx); err != nil && ctx.Err() == nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "hosts 동기화:", err)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
				}
			}
		},
	}
	cmd.Flags().StringVar(&path, "file", infra.HostsPath(), "동기화할 hosts 파일")
	cmd.Flags().BoolVar(&pullOnly, "pull-only", false, "웹에 저장된 변경만 받기")
	if watch {
		cmd.Flags().DurationVar(&interval, "interval", 15*time.Second, "자동 동기화 간격")
	}
	return cmd
}

func selectedWorkspace(vm infra.VM) bool {
	space := os.Getenv("INFRA_WORKSPACE")
	return space == "" || space == vm.Workspace || space == "기본" && vm.Workspace == ""
}
