package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	"github.com/Gu1llaum-3/sshm/internal/managed"
	"github.com/spf13/cobra"
)

type clientLoader func(context.Context) (managed.Client, error)

func copyCommand(load clientLoader) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "cp <원본> <대상>",
		Short: "VM과 파일 주고받기",
		Long:  "한쪽에 <별칭>:<경로>를 적습니다. 경로를 비우면 SSH 계정의 홈 폴더를 사용합니다. 파일 하나를 2GB까지 전송합니다.",
		Example: "  infra-admin cp app.tar.gz dev-api-01:/tmp/\n" +
			"  infra-admin cp dev-api-01:/var/log/app.log .",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			fromAlias, from, download := remotePath(args[0])
			toAlias, to, upload := remotePath(args[1])
			if download == upload {
				return errors.New("원본과 대상 중 한쪽만 <별칭>:<경로>로 입력하세요")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			client, err := load(ctx)
			if err != nil {
				return err
			}
			var saved string
			if upload {
				id, err := findManaged(ctx, client, toAlias)
				if err != nil {
					return err
				}
				if saved, err = client.Upload(ctx, id, args[0], to, force); err != nil {
					return err
				}
				saved = toAlias + ":" + saved
			} else {
				id, err := findManaged(ctx, client, fromAlias)
				if err != nil {
					return err
				}
				if saved, err = client.Download(ctx, id, from, args[1], force); err != nil {
					return err
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "저장했습니다: "+saved)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "같은 이름의 파일 바꾸기")
	return cmd
}

// remotePath splits alias:path. A single letter is a drive on Windows.
func remotePath(value string) (alias, path string, ok bool) {
	alias, path, ok = strings.Cut(value, ":")
	if !ok || alias == "" || strings.ContainsAny(alias, `/\.`) || runtime.GOOS == "windows" && len(alias) == 1 {
		return "", "", false
	}
	if path == "~" {
		path = ""
	}
	return alias, strings.TrimPrefix(path, "~/"), true
}

func statusCommand(load clientLoader) *cobra.Command {
	return &cobra.Command{
		Use: "status <별칭>", Short: "VM의 CPU, 메모리, 디스크 사용량 보기", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := load(cmd.Context())
			if err != nil {
				return err
			}
			id, err := findManaged(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			status, err := client.Status(cmd.Context(), id)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			line := func(name, value string) { fmt.Fprintf(out, "%-8s %s\n", name, value) }
			line("OS", strings.TrimSpace(status.System+" "+status.Kernel))
			line("Uptime", (time.Duration(status.Uptime) * time.Second).String())
			if status.CPU != nil {
				line("CPU", fmt.Sprintf("%.0f%% (%d코어)", *status.CPU, status.CPUs))
			}
			if len(status.Load) == 3 {
				line("Load", fmt.Sprintf("%.2f %.2f %.2f", status.Load[0], status.Load[1], status.Load[2]))
			}
			if status.Memory != nil {
				line("Memory", status.Memory.Text())
			}
			if status.Swap != nil {
				line("Swap", status.Swap.Text())
			}
			for _, disk := range status.Disks {
				line("Disk", fmt.Sprintf("%d%% (%s / %s) %s", disk.Percent, managed.SizeText(disk.Used), managed.SizeText(disk.Total), disk.Mount))
			}
			return nil
		},
	}
}
