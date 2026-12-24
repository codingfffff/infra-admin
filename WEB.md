# Infra Console 운영 안내

[Gu1llaum-3/sshm](https://github.com/Gu1llaum-3/sshm)의 터미널 UI에 중앙 VM 목록과 웹 터미널을 추가했습니다. 웹에서 VM을 등록하면 브라우저와 `sshm managed`에서 같은 목록을 열 수 있습니다. 관리 서버가 저장한 SSH 사용자와 비밀번호로 VM에 접속합니다.

## Docker Compose로 실행

서비스를 나누어 실행하는 구성입니다. 설정은 [compose.yaml](compose.yaml)에 있습니다.

| 서비스 | 역할 |
|---|---|
| `web` | nginx. 화면 파일 제공, 요청 전달, 로그인 요청 제한. 외부에 공개되는 유일한 서비스입니다. |
| `was` | 계정, 권한, 프로젝트, VM, hosts, 접속 이력, 작업 기록 API |
| `gateway` | SSH 터미널, 포트 포워딩, 파일 전송, 서버 상태, 연결 확인, 장애 알림. `--scale gateway=N`으로 늘릴 수 있습니다. |
| `db` | PostgreSQL. 계정, VM, hosts, 접속 이력, 장애 기록, 작업 기록을 저장합니다. |
| `redis` | 로그인 세션, 로그인 실패 제한, 세션 종료 요청, 연결 확인 결과를 저장합니다. |

`was`와 `gateway`는 같은 이미지를 `SSHM_WEB_ROLE`(`api`, `gateway`)만 다르게 실행합니다. `db`와 `redis`는 내부 네트워크에만 연결됩니다.

```sh
./scripts/compose-init.sh
docker compose up -d --build --wait
docker compose exec was webgate set-admin admin
```

[http://127.0.0.1:8788](http://127.0.0.1:8788)을 엽니다. 기존 서버가 8788 포트를 쓰고 있다면 먼저 종료하거나 `.env`의 `WEB_PORT`를 바꿉니다. 웹의 **CLI** 메뉴에 이 서버에 맞는 설치 명령이 있습니다.

```sh
curl -fsSL http://127.0.0.1:8788/cli/install.sh | sh -s -- http://127.0.0.1:8788
```

CLI를 `~/.local/bin`에 설치하고 브라우저를 엽니다. 터미널과 같은 확인 코드인지 보고 승인하면 웹에 로그인한 계정으로 CLI가 연결됩니다.

### 기존 데이터 가져오기

단독 서버의 `sshm-web-data`를 가져옵니다. `set-admin`보다 먼저, VM이 없는 새 환경에서 실행합니다. 원본은 읽기만 하며 SSH 비밀번호는 새 키로 다시 암호화합니다.

```sh
docker compose run --rm -v "$PWD/sshm-web-data:/import:ro" was import /import
```

Linux에서 파일 권한 오류가 나면 `run` 뒤에 `--user 0 --cap-add DAC_READ_SEARCH`를 추가합니다.

### 설정과 백업

`.env`에서 `WEB_PORT`, `WEB_BIND`(기본 `127.0.0.1`), `SSHM_WEB_PUBLIC_URL`, `SSHM_WEB_CHECK_INTERVAL`, `IMPORT_HOSTS_FILE`, `SSHM_WEB_HOSTS_TOKEN`, `SSHM_WEB_HOSTS_WRITE_TOKEN`을 지정할 수 있습니다. 외부에 공개할 때는 HTTPS 프록시를 `web` 앞에 두고 `SSHM_WEB_PUBLIC_URL`을 `https://` 주소로 설정합니다.

`db`와 `key` 볼륨을 함께 백업해야 합니다. `key` 볼륨을 잃으면 저장된 SSH 비밀번호를 복호화할 수 없습니다. `docker compose down -v`는 모든 데이터를 삭제합니다.

`./scripts/test-cluster.sh`는 임시 PostgreSQL과 Redis 컨테이너에서 서비스 분리 구성을 검증합니다.

## 단독 실행

Go 1.27.1 이상과 npm을 설치한 뒤 이 폴더에서 실행합니다.

```sh
npm ci
go run ./cmd/webgate
```

[http://127.0.0.1:8788](http://127.0.0.1:8788)을 엽니다. 처음 실행할 때 서버와 같은 컴퓨터에서 **관리자 계정 등록** 화면이 열립니다. 사용할 아이디와 비밀번호를 직접 입력하면 됩니다. 등록 후에는 오른쪽 위의 계정 이름을 눌러 비밀번호를 바꿀 수 있습니다.

외부에 HTTPS로 배포할 때는 `go run ./cmd/webgate set-admin <아이디>`를 서버에서 실행해 초기 계정을 설정할 수 있습니다.

### 사용자와 접속 권한

사용자는 로그인 화면의 **사용자 회원가입**에서 이름, 전화번호, 소속, 아이디, 비밀번호를 등록하고 **프로젝트**에서 참가를 신청합니다. 프로젝트 관리자나 시스템 관리자가 **접근 권한**에서 승인하면 그 프로젝트의 서버만 조회하고 접속할 수 있습니다. 관리자는 신청 없이 멤버를 직접 추가할 수도 있습니다. 멤버에서 제외하거나 기한이 지나면 열려 있는 접속이 끊깁니다. Docker Compose에서는 약 2초, 단독 실행에서는 약 10초 안에 반영됩니다. [역할별 권한](README.md#프로젝트와-역할)

시스템 관리자는 **사용자** 메뉴에서 다음 작업을 합니다.

- **시스템 관리자로 지정**: 모든 프로젝트와 사용자를 관리하게 합니다. 처음 등록한 관리자 계정은 이 목록에 나오지 않으며 해제할 수 없습니다.
- **임시 비밀번호 발급**: 기존 비밀번호를 무효로 하고 모든 기기에서 로그아웃합니다. 임시 비밀번호는 한 번만 표시되며, 사용자는 웹에서 새 비밀번호를 정해야 계속할 수 있습니다.
- **계정 사용 중지**: 로그인과 열린 접속을 막습니다. 프로젝트와 권한은 남으므로 나중에 다시 사용하게 할 수 있습니다.
- **계정 삭제**: 접속 권한과 개인 SSH 계정까지 지웁니다.

본인 계정의 역할과 상태는 다른 시스템 관리자가 변경합니다.

이전 버전에서 작업 공간 전체 권한을 받은 사용자는 처음 실행할 때 같은 이름의 프로젝트 멤버로 바뀝니다. 개별 서버 권한은 그대로 유지됩니다.

회원이 터미널에서 처음 연결할 때는 `infra-admin login <서버 주소>`를 실행하고 브라우저에서 승인합니다. 연락처는 시스템 관리자의 **사용자** 메뉴에서만 조회됩니다. 프로젝트 관리자는 멤버와 신청자의 이름, 아이디, 소속만 볼 수 있습니다.

실행 파일이 필요하면 Windows에서 `go build -o .\dist\windows-amd64\webgate.exe ./cmd/webgate`를 실행합니다. Mac에서는 `go build -o ./bin/webgate ./cmd/webgate`로 현재 Mac에 맞는 실행 파일을 빌드합니다. 웹 UI의 브라우저 의존성은 `npm ci`로 설치합니다.

Windows와 macOS 설치 스크립트는 hosts 파일에 `infra-admin.com`을 등록합니다. Windows는 `http://infra-admin.com`에서 열리고, macOS는 웹 서버 포트를 직접 사용하는 `http://infra-admin.com:8788`에서 열립니다. macOS에서 이전 버전의 전달 서비스를 없애려면 `sudo /bin/sh ./scripts/enable-local-domain-macos.sh`를 실행합니다. 기본 설정에서는 `http://127.0.0.1:8788`로도 접속할 수 있습니다. [운영체제별 설치 방법](README.md)

## VM 등록과 접속

웹의 **서버 등록**에서 별칭, 주소, SSH 계정과 비밀번호 또는 SSH 키를 입력하고 **등록**을 누릅니다. **터미널 열기**는 VM 목록에서 사용할 수 있습니다. **전체 연결 확인**은 등록된 모든 VM에 저장된 정보로 SSH 로그인할 수 있는지 검사합니다.

VM의 SSH 서버에서 등록한 계정의 비밀번호 또는 공개 키 인증을 허용하고, Infra Console 서버에서 VM의 주소와 SSH 포트에 접근할 수 있어야 합니다. 앱은 첫 연결에서 받은 SSH 서버 키를 기억하고 이후 연결에서 확인합니다. VM을 재설치해 키가 바뀌었다면 대상 VM을 확인한 뒤 시스템 관리자나 해당 프로젝트 관리자가 VM 정보 패널의 **SSH 서버 키**에서 초기화를 누릅니다.

### SSH 키로 접속

비밀번호 로그인을 막은 VM은 **SSH 인증 방식**에서 **SSH 키**를 고르고 개인 키를 붙여 넣거나 파일로 선택합니다. OpenSSH와 PEM 형식을 지원하며 PuTTY의 `.ppk`는 OpenSSH 형식으로 변환해야 합니다. 암호가 걸린 키는 등록할 때 키 암호를 한 번 입력합니다. 서버는 키 암호를 저장하지 않고, 개인 키를 SSH 비밀번호와 같은 방식으로 암호화해 보관합니다. **내 SSH 계정**에도 키를 저장할 수 있습니다.

### 여러 터미널 열기

웹에서 연 터미널은 화면 아래에 탭으로 쌓입니다. 같은 VM을 여러 번 열 수도 있습니다. 탭을 접어도 연결은 유지되며, 탭을 닫거나 로그아웃하거나 페이지를 새로 고치면 끊어집니다.

### 파일 전송의 동작

파일은 서버에 저장하지 않고 브라우저나 CLI와 VM 사이로 바로 흘려보냅니다. 올리는 파일은 같은 폴더의 임시 파일(`.infra-upload-…`)에 쓴 뒤 이름을 바꿉니다. 1분 동안 진행이 없거나 두 시간이 지나면 끊습니다. `gateway` 하나가 파일 작업과 서버 상태를 동시에 8건까지 처리합니다. `web` 앞에 별도 프록시를 둔다면 그 프록시에서도 요청 크기 제한을 2GB로 늘리고 요청 버퍼링을 꺼야 합니다. [사용법](README.md#파일-전송)

### 작업 기록

관리자는 **기록 → 관리 작업**에서 VM 변경, 일괄 수정, 파일 전송, SSH 서버 키 초기화, 프로젝트와 멤버 변경, 바로가기와 공용 명령, 알림 채널 변경, 참가 신청과 처리, 접속 권한 변경, 시스템 관리자 지정, 계정 사용 중지, 임시 비밀번호 발급, 계정 삭제, CLI 기기 연결과 해제, 비밀번호 변경, hosts 수정을 작업자와 시각별로 볼 수 있습니다. 비밀번호와 키 값은 기록하지 않습니다. 화면에는 최근 1,000건을 표시합니다. 단독 실행에서는 `audit.json`에 최근 1,000건을 보관하고, Docker Compose에서는 PostgreSQL에 모두 보관합니다.

### 장애 알림의 저장과 전송

알림 웹훅 주소는 SSH 비밀번호와 같은 키로 암호화해 저장하고, 화면에는 호스트 이름만 표시합니다. Docker Compose에서는 자동 알림을 `gateway`가, 시험 전송을 `was`가 보내므로 두 서비스에서 웹훅 주소에 닿아야 합니다. 여러 `gateway`를 실행해도 자동 확인과 알림은 한 번만 수행합니다. 전송에 실패하면 세 번까지 시도하고 마지막 오류를 **기록 → 장애**에 표시합니다. 끝난 장애는 최근 500건을 보관합니다. 단독 실행에서는 `alerts.json`에 저장합니다.

## 터미널에서 VM 열기

Windows에서는 `go build -o .\bin\infra-admin.exe .`으로 빌드하고 프로젝트의 `bin` 디렉터리를 PATH에 추가합니다. macOS에서는 `bash ./scripts/install-macos-cli.sh`로 `~/.local/bin`에 설치하고 zsh에 PATH를 등록합니다. 전체 macOS 설치 스크립트에도 이 단계가 포함됩니다.

```sh
infra-admin
infra-admin dev-api-01
```

로컬 서버를 실행한 OS 사용자 계정에서는 `infra-admin`을 비밀번호 입력 없이 열 수 있습니다. 외부 서버에 처음 연결하려면 `infra-admin login https://sshm.example.com`을 실행합니다.

- CLI 로그인은 30일 동안 유지됩니다. 만료된 뒤 터미널에서 실행하면 브라우저 승인 화면이 다시 열립니다.
- 웹의 **CLI → 연결된 기기**에서 로그인한 기기를 보고 연결을 해제할 수 있습니다. 터미널에서는 `infra-admin logout`을 사용합니다.
- 브라우저를 쓸 수 없으면 `infra-admin login --user <아이디> <서버 주소>`로 비밀번호를 입력합니다.

`infra-admin`에서 `Tab`과 `Shift+Tab`으로 **전체**와 프로젝트를 전환합니다. `/`로 이름, 주소, 프로젝트 또는 태그를 검색하고 방향키와 Enter로 선택합니다. SSH에서 `exit`하면 목록으로 돌아옵니다. 연결 상태는 시작할 때 확인하며, `Ctrl+R`로 목록과 상태를 다시 확인할 수 있습니다.

## hosts 미리보기와 동기화

웹 메뉴의 **hosts**에서 VM의 IP 매핑을 미리보고 추가·수정·삭제할 수 있습니다. 관리자 권한이 있는 셸에서 `infra-admin hosts watch`를 실행하면 웹과 시스템 hosts의 `BEGIN INFRA ADMIN` 및 `END INFRA ADMIN` 사이를 자동으로 동기화합니다. 시스템 파일을 직접 편집할 때는 해당 블록 안을 수정합니다. 서로 다른 이름의 동시 편집은 합쳐지며, 같은 이름에 충돌이 있으면 양쪽 값을 확인할 때까지 해당 동기화를 보류합니다.

한 번 동기화할 때는 `infra-admin hosts sync`를 사용합니다. 웹에서 내려받기만 하려면 `--pull-only`를 추가합니다. 백그라운드 실행에는 서버의 `SSHM_WEB_HOSTS_WRITE_TOKEN_FILE`과 CLI의 `SSHM_MANAGED_TOKEN_FILE`을 같은 전용 토큰 파일로 설정하고 `SSHM_MANAGED_URL`을 지정합니다. Windows 배경 실행 스크립트를 사용할 때는 `go build -o .\dist\windows-amd64\infra-admin.exe .`로 실행 파일을 준비하고, 관리자 PowerShell에서 `.\scripts\start-hosts-sync.ps1`을 실행합니다.

## Docker에서 로컬 도메인과 hosts 파일

호스트의 hosts 파일에 `127.0.0.1 infra-admin.com`을 등록합니다. macOS에서는 컨테이너를 만들 때 `-p 127.0.0.1:8788:8788 -e SSHM_WEB_PUBLIC_URL=http://infra-admin.com:8788`을 사용합니다. Windows에서 포트 번호 없이 열려면 로컬 포트 80이 비어 있을 때 `-p 127.0.0.1:80:8788 -e SSHM_WEB_PUBLIC_URL=http://infra-admin.com`을 사용합니다. [Docker 포트 공개](https://docs.docker.com/engine/network/port-publishing/)

**hosts에서 가져오기**는 기본적으로 컨테이너 내부의 `/etc/hosts`를 읽습니다. 호스트 컴퓨터의 파일을 가져오려면 컨테이너를 만들 때 아래 두 인수를 추가합니다. macOS의 예시이며 Windows에서는 `source`를 실제 시스템 hosts 경로로 바꿉니다.

```sh
--mount type=bind,source=/private/etc/hosts,target=/host-hosts,readonly
-e SSHM_WEB_IMPORT_HOSTS_FILE=/host-hosts
```

## 저장과 배포

- 서버는 관리자 비밀번호의 bcrypt 해시와 VM 인벤토리를 `sshm-web-data`에 저장합니다. VM SSH 비밀번호는 AES-GCM으로 암호화해 저장하며, 웹과 CLI는 인증된 터미널 연결을 통해 VM에 접속합니다.
- `SSHM_WEB_DATA_FILE`로 VM 인벤토리 위치를, `SSHM_WEB_KEY_FILE`로 암호화 키 파일의 위치를 지정할 수 있습니다. 호스트를 옮길 때는 데이터를 복사하고 암호화 키도 별도로 이전해야 등록된 비밀번호를 사용할 수 있습니다.
- 원격 접속은 HTTPS 리버스 프록시로 WebSocket 연결을 전달하고 `SSHM_WEB_PUBLIC_URL`에 실제 외부 주소를 설정합니다. 로컬 리스너의 기본 포트는 `8788`이며 `SSHM_WEB_PORT`로 변경할 수 있습니다.

`go test ./cmd/webgate ./internal/infra ./internal/managed`로 웹과 SSH 접속, 사용자 권한 및 hosts 동기화를 검증합니다. 터미널 관리 화면은 `go test ./internal/ui -run '^TestManaged'`로 검증합니다.
