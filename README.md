# Infra Console

서버를 프로젝트로 묶고, 프로젝트에 참가한 사람만 SSH로 접속하게 관리합니다. 브라우저의 웹 터미널이나 `infra-admin` 명령으로 접속할 수 있습니다.

- [Windows 설치와 실행](#windows-설치와-실행)
- [macOS 설치와 실행](#macos-설치와-실행)
- [Docker로 실행](#docker로-실행)
- [웹과 CLI 사용법](#웹과-cli-사용법)

아래 `git clone` 명령은 GitHub에서 코드를 받아 `sshm-web` 폴더에 저장합니다. 저장소 접근이 제한되어 있으면 권한이 있는 GitHub 계정으로 인증합니다. [Infra Console 소스 저장소](https://github.com/codingfffff/infra-admin)

## Windows 설치와 실행

### 1. 개발 도구 설치

Windows용 Git, Go 1.27.1 이상, npm이 포함된 Node.js LTS를 설치합니다. 설치 후 PowerShell을 새로 엽니다. [Git for Windows](https://git-scm.com/install/windows) · [Go 다운로드](https://go.dev/dl/) · [Node.js 다운로드](https://nodejs.org/en/download)

```powershell
git --version
go version
node --version
npm.cmd --version
```

### 2. 코드 복제와 웹 서버 실행

프로젝트를 저장할 폴더에서 PowerShell 명령을 실행합니다. 설치 스크립트는 웹 터미널 의존성을 설치하고 Windows의 관리자 확인 후 로컬 도메인을 등록합니다.

```powershell
git clone https://github.com/codingfffff/infra-admin.git sshm-web
Set-Location .\sshm-web
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\install-windows.ps1
go run ./cmd/webgate
```

같은 PC의 브라우저에서 주소를 열고 첫 관리자 계정을 등록합니다. 서버 로그가 나오는 PowerShell 창은 열어 둡니다. [http://infra-admin.com](http://infra-admin.com)

### 3. CLI 빌드와 실행

새 PowerShell을 열고 복제한 `sshm-web` 폴더에서 아래 명령을 실행합니다.

```powershell
New-Item -ItemType Directory -Path .\bin -Force | Out-Null
go build -o .\bin\infra-admin.exe .
$env:Path = "$(Join-Path (Get-Location) 'bin');$env:Path"
infra-admin
```

새 PowerShell에서도 `infra-admin` 명령을 쓰려면 **사용자 환경 변수 → Path**에 `sshm-web\bin`의 절대 경로를 추가합니다. [hosts 동기화](WEB.md#hosts-미리보기와-동기화)

## macOS 설치와 실행

### 1. 개발 도구 설치

Apple 메뉴의 **이 Mac에 관하여**에서 칩을 확인합니다. Apple Silicon은 `arm64`, Intel은 `amd64` 또는 `x64` 설치 파일을 사용합니다. Mac에 맞는 Go 1.27.1 이상과 npm이 포함된 Node.js LTS를 설치합니다. [macOS용 Go 다운로드](https://go.dev/dl/) · [macOS용 Node.js 다운로드](https://nodejs.org/en/download)

Git이 설치되어 있지 않으면 `xcode-select --install`을 실행하고 화면 안내에 따라 Command Line Tools를 설치합니다. 이후 터미널을 새로 열고 다음 명령을 확인합니다. [macOS용 Git 설치](https://git-scm.com/install/mac)

```sh
git --version
go version
node --version
npm --version
```

### 2. 코드 복제와 웹 서버 실행

프로젝트를 저장할 폴더에서 터미널 명령을 실행합니다. 설치 스크립트는 웹 터미널 의존성과 CLI를 설치한 뒤 `sudo`로 로컬 도메인을 등록합니다. 웹 서버는 일반 계정으로 실행합니다.

```sh
git clone https://github.com/codingfffff/infra-admin.git sshm-web
cd sshm-web
bash ./scripts/install-macos.sh
go run ./cmd/webgate
```

같은 Mac의 브라우저에서 주소를 열고 첫 관리자 계정을 등록합니다. 서버 로그가 나오는 터미널 창은 열어 둡니다. [http://infra-admin.com:8788](http://infra-admin.com:8788)

이전 버전에서 80번 포트 전달을 이미 설정했다면 업데이트 후 아래 명령을 한 번 실행합니다. 기존 Infra Console 전달 서비스를 정리한 뒤 웹 서버를 다시 시작합니다.

```sh
sudo /bin/sh ./scripts/enable-local-domain-macos.sh
```

### 3. 어디서든 CLI 실행

설치 스크립트가 `~/.local/bin/infra-admin`에 CLI를 설치하고 `~/.zshrc`에 PATH 설정을 추가합니다. 새 터미널을 열면 어떤 폴더에서든 `infra-admin`을 실행할 수 있습니다. 현재 zsh에 바로 적용하려면 아래 명령을 실행합니다.

```zsh
source "${ZDOTDIR:-$HOME}/.zshrc"
infra-admin
```

이미 설치했거나 Docker 서버에 연결할 CLI만 필요하다면 저장소 폴더에서 아래 명령만 실행합니다. Go가 필요하며 일반 사용자 계정으로 실행합니다.

```sh
bash ./scripts/install-macos-cli.sh
```

macOS의 `/etc/hosts`를 동기화하려면 쓰기 권한과 동기화 설정이 필요합니다. [hosts 동기화](WEB.md#hosts-미리보기와-동기화)

## Docker로 실행

web, was, gateway, PostgreSQL, Redis로 나누어 실행하려면 [Docker Compose 안내](WEB.md#docker-compose로-실행)를 따릅니다. 아래는 컨테이너 하나로 실행하는 방법입니다.

Windows와 Mac에서는 Linux 컨테이너 모드의 Docker Desktop을 실행합니다. 코드를 복제한 `sshm-web` 폴더에서 이미지를 빌드합니다. Go와 웹 터미널 의존성은 이미지 빌드 과정에서 설치됩니다.

```sh
git clone https://github.com/codingfffff/infra-admin.git sshm-web
cd sshm-web
docker build -t infra-console .
```

새 데이터 볼륨을 만들고 최초 관리자 계정을 설정합니다. `admin`은 원하는 아이디로 바꿀 수 있습니다. 비밀번호는 실행 후 터미널 프롬프트에서 입력합니다. 같은 볼륨을 재사용할 때는 이 단계를 건너뜁니다.

```sh
docker volume create infra-console-data
docker run --rm -it -v infra-console-data:/data infra-console set-admin admin
```

웹 서버를 백그라운드로 시작합니다. 서버 포트는 현재 컴퓨터의 루프백에 공개됩니다. [Docker 포트 공개](https://docs.docker.com/engine/network/port-publishing/)

```sh
docker run -d --name infra-console --restart unless-stopped -p 127.0.0.1:8788:8788 -v infra-console-data:/data infra-console
```

브라우저에서 접속해 위에서 설정한 계정으로 로그인합니다. SSH에 사용할 VM 주소와 포트는 컨테이너에서 접근할 수 있어야 합니다. 서버 로그는 `docker logs infra-console`로 확인합니다. `docker stop infra-console`로 중지하고 `docker start infra-console`로 다시 시작합니다. 계정, VM, 암호화 키는 `infra-console-data` 볼륨에 보관됩니다. [http://127.0.0.1:8788](http://127.0.0.1:8788) · [Docker 볼륨](https://docs.docker.com/engine/storage/volumes/)

### Docker에서 로컬 도메인과 hosts 파일 사용

- 로컬 도메인을 쓰려면 컨테이너를 만들 때 `SSHM_WEB_PUBLIC_URL`을 실제 접속 주소로 설정합니다. macOS의 기본 주소는 `http://infra-admin.com:8788`입니다. [운영 안내](WEB.md#docker에서-로컬-도메인과-hosts-파일)
- **hosts에서 가져오기**로 컨테이너를 실행하는 컴퓨터의 파일을 읽으려면 hosts 파일을 읽기 전용으로 연결합니다. [운영 안내](WEB.md#docker에서-로컬-도메인과-hosts-파일)
- macOS 호스트에서 CLI만 설치하려면 `bash ./scripts/install-macos-cli.sh`를 실행합니다. `infra-admin login http://127.0.0.1:8788`을 실행하고 브라우저에서 승인합니다. 도메인을 설정했다면 로그인 명령에도 `http://infra-admin.com:8788`처럼 브라우저에서 사용하는 주소를 입력합니다.

## 웹과 CLI 사용법

### 첫 관리자 등록과 VM 접속

1. **관리자 계정 등록**에서 사용할 아이디와 비밀번호를 입력합니다. 기존 데이터가 있는 서버는 로그인 화면이 열립니다.
2. **프로젝트 → 프로젝트 생성**에서 서버를 나눌 프로젝트를 만듭니다. 나누지 않아도 되면 건너뛰세요. 서버는 `기본` 프로젝트에 등록됩니다.
3. **서버 등록**에서 별칭, IP 주소 또는 호스트 이름, SSH 포트, SSH 계정과 비밀번호 또는 SSH 키를 입력합니다. 프로젝트를 선택하고 **등록**을 누릅니다.
4. **전체 연결 확인**으로 등록된 VM의 SSH 접속 상태를 확인합니다. VM 행의 **터미널 열기**를 누르면 브라우저에서 접속할 수 있습니다. 웹 서버에서 VM의 SSH 포트에 접근할 수 있어야 하며, VM은 등록한 SSH 계정의 비밀번호 또는 공개 키 인증을 허용해야 합니다.

기존 hosts 파일의 항목으로 등록하려면 **서버 → hosts에서 가져오기**에서 항목을 고르세요. 서버 등록 화면에 별칭과 IP가 채워집니다. SSH 계정과 비밀번호를 입력해 등록합니다. 가져온 VM은 기존 시스템 hosts 항목을 유지하도록 기본적으로 hosts 자동 관리에서 제외됩니다.

서버는 `Ctrl+C`로 종료합니다. 다시 사용할 때는 같은 폴더에서 `go run ./cmd/webgate`를 실행합니다. 계정, VM, 암호화 키는 기본적으로 `sshm-web-data/`에 저장됩니다. 기존 Windows 서버의 계정과 VM을 Mac 서버로 옮기려면 이 데이터 폴더도 안전하게 이전해야 합니다. [데이터 저장과 이전](WEB.md#저장과-배포)

### CLI에서 VM 접속

같은 컴퓨터에서 기본 설정으로 웹 서버를 실행한 운영체제 계정은 `infra-admin`을 별도 비밀번호 입력 없이 사용할 수 있습니다.

| 조작 | 기능 |
| --- | --- |
| `Tab` / `Shift+Tab` | 전체 VM과 프로젝트 전환 |
| `/` | VM 검색 |
| `↑` / `↓`, `Enter` | VM 선택 및 접속 |
| `Ctrl+R` | 목록과 SSH 연결 상태 새로 확인 |
| `exit` | SSH 세션 종료 후 VM 목록으로 돌아가기 |
| `Esc` | VM 목록 화면 종료 |

`infra-admin dev-api-01`처럼 실제 VM 별칭을 인수로 주면 바로 접속합니다.

### 다른 컴퓨터에서 같은 서버 사용

운영 중인 서버에 접속하려면 브라우저에서 그 서버의 HTTPS 주소를 엽니다. Docker Compose로 실행하는 서버는 웹의 **CLI** 메뉴에 설치 명령이 있습니다. 직접 빌드한 CLI는 아래 명령으로 로그인합니다. 브라우저가 열리면 터미널과 같은 확인 코드인지 보고 승인합니다. [HTTPS 서버 배포](WEB.md#저장과-배포)

```sh
infra-admin login https://infra.example.com
infra-admin
```

사용자는 웹 로그인 화면의 **사용자 회원가입**에서 가입한 뒤 **프로젝트** 메뉴에서 참가를 신청합니다. 승인되면 그 프로젝트의 서버에 웹과 CLI로 접속할 수 있습니다. 본인 비밀번호는 오른쪽 위의 계정 이름을 눌러 변경하며, 입력칸의 눈 아이콘으로 입력값을 표시하거나 숨길 수 있습니다.

터미널 UI는 [Gu1llaum-3/sshm](https://github.com/Gu1llaum-3/sshm)을 기반으로 합니다. [MIT 라이선스](LICENSE)를 따릅니다.

## 프로젝트와 역할

| 역할 | 할 수 있는 일 |
|---|---|
| 시스템 관리자 | 모든 프로젝트와 서버, 사용자, 기록, hosts를 관리합니다. 여러 명을 지정할 수 있습니다. |
| 프로젝트 관리자 | 맡은 프로젝트의 소개, 서버, 바로가기, 멤버를 관리하고 참가 신청을 승인하거나 반려합니다. |
| 멤버 | 참가한 프로젝트의 서버에 접속합니다. |

1. 시스템 관리자가 **프로젝트 → 프로젝트 생성**에서 이름과 소개를 입력합니다. **참가 신청 받기**를 켜면 모든 사용자가 이름과 소개를 볼 수 있습니다. 서버 목록과 주소는 승인된 뒤에 보입니다.
2. **서버 → 서버 등록**에서 프로젝트를 선택해 서버를 등록합니다.
3. 사용자가 **프로젝트**에서 사유와 기간을 적어 신청합니다.
4. 프로젝트 관리자나 시스템 관리자가 **접근 권한**에서 기간을 정해 승인합니다. 기한이 지나면 접속 권한이 없어지고 열려 있던 접속도 끊깁니다.

### 이전 버전의 그룹

서버를 나누는 단위는 프로젝트 하나입니다. 이전 버전에서 만든 그룹은 새 버전을 처음 실행할 때 한 번 바뀝니다.

- `기본` 프로젝트에 있던 서버는 그룹 이름과 같은 프로젝트로 옮깁니다. `기본`의 멤버는 새 프로젝트에도 같은 역할과 기한으로 추가되고, `기본`의 알림 채널도 복사됩니다.
- 이미 다른 프로젝트에 있던 서버는 그대로 두고 그룹 이름을 태그로 남깁니다.
- 그룹과 이름이 같은 프로젝트가 이미 있으면 서버를 옮기지 않고 태그로 남깁니다. 그 프로젝트의 멤버에게 새 권한이 생기지 않게 하기 위해서입니다.

## 접속 운영

서버 등록 또는 편집에서 프로젝트, 담당자, 운영 메모, VPN IP를 저장합니다. 프로젝트를 지정하지 않은 기존 서버는 `기본` 프로젝트에 표시됩니다. 서버 화면에서 프로젝트, 환경, 태그로 목록을 좁힐 수 있습니다. 프로젝트에 참가하지 않은 사용자에게 서버 하나만 열어 주려면 **사용자**의 개별 서버 권한을 사용합니다.

- **환경**을 개발, 스테이징, 운영 중에서 지정하면 서버 이름과 터미널 탭에 표시됩니다. CLI 목록에서는 태그로 보이며 `infra-admin list`에는 `env` 값(`dev`, `stg`, `prd`)으로 나옵니다.
- **서버 → 여러 대 편집**에서 서버를 고르면 환경, 프로젝트, 담당자, 태그를 한 번에 바꿉니다. 고르지 않은 항목은 서버마다 그대로 남습니다. 검색어를 바꿔 가며 이어서 선택할 수 있습니다.
- 서버 목록의 별을 누르면 **홈**의 즐겨찾기에 추가됩니다. 웹이나 CLI로 접속에 성공한 서버는 **최근 접속**에 최근 5대까지 표시됩니다. 두 목록은 계정마다 따로 저장됩니다.
- **서비스 바로가기**에는 모니터링, 배포 도구, 위키 같은 웹 주소를 등록합니다. 프로젝트 관리자는 맡은 프로젝트의 멤버에게, 시스템 관리자는 모든 사용자에게도 표시할 수 있습니다. 주소만 저장하므로 각 서비스의 로그인과 권한은 그대로 적용됩니다.
- VM을 선택하면 열리는 정보 패널에서 기본 주소와 VPN 경로를 선택합니다. 두 주소는 같은 SSH 서버를 가리켜야 하며 VPN은 웹 서버가 접근할 수 있어야 합니다. 기본 주소로 먼저 연결해 서버 키를 확인하세요.
- **내 SSH 계정**에 저장한 사용자와 비밀번호 또는 SSH 키는 해당 사용자와 VM 조합에만 적용됩니다. 웹과 CLI에서 다음 연결부터 사용합니다. 기본 계정 사용을 누르면 개인 자격 증명이 삭제됩니다.
- **기록**에서 관리자가 웹, CLI, 포워딩 연결의 시작·종료 시간을 보고 진행 중인 연결을 종료할 수 있습니다. 최근 1,000건을 보관하며 화면은 5초 간격으로 갱신됩니다.
- 서버는 기본 5분마다 등록된 VM의 기본 주소와 기본 SSH 계정을 확인합니다. 서버 환경 변수 `SSHM_WEB_CHECK_INTERVAL`에 `15m` 등 1분 이상의 간격을 설정하거나 `0`으로 끌 수 있습니다. **확인 필요** 버튼을 누르면 실패한 VM만 표시합니다.

### 파일 전송

서버 정보 패널이나 터미널의 **파일**에서 폴더를 열어 파일을 내려받거나 올립니다. 터미널에 접속할 수 있는 사용자만 쓸 수 있고, 그 사용자가 터미널에서 쓰는 SSH 계정의 권한으로 동작합니다. 점프 호스트, VPN 경로, 내 SSH 계정도 그대로 적용됩니다.

```sh
infra-admin cp app.tar.gz dev-api-01:/tmp/
infra-admin cp dev-api-01:/var/log/app.log .
```

- 파일 하나를 2GB까지 전송합니다. 폴더는 압축한 뒤 전송하세요.
- 같은 이름의 파일은 확인한 뒤에만 바꿉니다. CLI에서는 `--force`를 붙입니다. 파일 권한은 유지됩니다.
- 전송이 끊기면 올리던 파일을 지우므로 원래 파일이 깨지지 않습니다.
- 서버의 SSH 서비스에서 SFTP를 허용해야 합니다. 폴더 생성, 이름 변경, 삭제는 터미널에서 합니다.
- 전송은 **기록 → 접속**에, 파일 경로와 크기는 **기록 → 관리 작업**에 남습니다.

### 서버 상태

서버 정보 패널의 **서버 상태 → 확인**을 누르면 CPU, 메모리, 스왑, 디스크 사용량을 보여 줍니다. CLI에서는 `infra-admin status dev-api-01`을 실행합니다. 누를 때만 SSH로 접속해 읽으며, 서버에 설치할 것은 없습니다. Linux 서버에서 동작합니다.

### 자주 쓰는 명령

터미널의 **명령**에서 자주 입력하는 명령을 저장하고 꺼내 씁니다. 고른 명령은 터미널에 입력만 되며, 확인하고 Enter를 눌러야 실행됩니다.

- **나만**으로 저장한 명령은 본인에게만 보입니다. 계정마다 100개까지 저장합니다.
- 프로젝트 관리자는 맡은 프로젝트의 멤버에게, 시스템 관리자는 모든 사용자에게도 표시할 수 있습니다.
- 명령은 암호화하지 않습니다. 비밀번호나 토큰을 넣지 마세요.

### 점프 호스트

Infra Console에서 바로 닿지 않는 서버는 다른 서버를 거쳐 접속합니다. 거쳐 갈 서버를 먼저 등록하고, 대상 서버의 **점프 호스트**에서 고르세요. 웹 터미널, CLI, 포트 포워딩, 연결 확인에 모두 적용됩니다.

- 점프 호스트에는 그 서버에 등록된 기본 SSH 계정으로 접속합니다. 멤버에게 점프 호스트의 접속 권한을 따로 줄 필요는 없습니다.
- 점프 호스트의 SSH 서버가 TCP 포워딩(`AllowTcpForwarding`)을 허용해야 합니다. 대상 서버의 DNS 이름은 점프 호스트에서 해석합니다.
- 점프 호스트는 한 단계만 거칠 수 있습니다. 다른 서버가 점프 호스트로 쓰는 서버는 삭제할 수 없습니다.
- 점프 호스트를 바꾸면 주소를 바꿀 때처럼 SSH 비밀번호나 키를 다시 입력해야 합니다. **내 SSH 계정**을 저장한 사용자도 다시 등록해야 합니다.
- 프로젝트 관리자는 맡은 프로젝트의 서버만 점프 호스트로 지정할 수 있습니다. 다른 프로젝트의 서버는 시스템 관리자가 지정합니다.
- VPN 경로로 접속하면 점프 호스트를 거치지 않습니다.

### 장애 알림

자동 연결 확인에 두 번 연속 실패하면 장애로 기록합니다. 기본 간격 5분에서는 접속이 끊긴 뒤 대략 5~10분 안에 알게 됩니다. 접속할 수 없는 서버는 권한이 있는 사용자의 **홈**에 표시됩니다.

시스템 관리자는 **기록 → 장애**에서 지난 장애를 보고 알림 채널을 추가합니다. Slack, Mattermost, Discord, Google Chat에서 만든 수신 웹훅 주소를 넣고 **시험 전송**으로 확인하세요. 채널마다 모든 서버 또는 한 프로젝트를 고를 수 있습니다. 접속 실패와 복구를 한 번씩 보내며, 같은 확인에서 여러 대가 실패하면 메시지 하나로 묶습니다. 메시지에는 서버 별칭, 프로젝트, 환경, 원인이 들어가고 서버 주소는 넣지 않습니다. `SSHM_WEB_CHECK_INTERVAL=0`이면 알림도 보내지 않습니다.

```shell
infra-admin --workspace 개발
infra-admin --network vpn connect dev-api
infra-admin forward dev-api 15432 5432
```

마지막 명령이 실행되는 동안 내 컴퓨터의 `127.0.0.1:15432`로 연결하면 선택한 VM의 `127.0.0.1:5432`에 도달합니다. VM의 SSH 서버가 TCP 포워딩을 허용해야 합니다. Ctrl+C로 종료합니다.

### 연결 문제 찾기

VM 목록에서 **연결 실패 우선**으로 정렬하거나 **확인 필요**를 눌러 실패한 VM만 볼 수 있습니다. VM 정보 패널에서 기본 SSH 계정의 마지막 확인 시각과 DNS 실패, 연결 거부, 시간 초과, 인증 실패, 서버 키 변경에 맞는 확인 항목을 볼 수 있습니다. **기록**에서는 VM 이름, 사용자, 상태를 검색하고 웹·CLI·포워딩 경로로 좁힐 수 있습니다.

터미널에서는 `infra-admin list`로 접근 권한이 있는 VM의 기본 주소와 최근 확인 결과를 JSON으로 출력합니다. `infra-admin list --workspace 개발`은 `개발` 프로젝트만 조회합니다. 두 명령 모두 기존 점검 결과를 사용합니다.
