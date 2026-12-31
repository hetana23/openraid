# Docker 앱 (Docker + Compose)

- 상태: **구현됨** (2026-12-02, VM 시험) — 엔진, compose 앱 만들기/편집/시작/정지/삭제/로그, 간단 폼, CPU·메모리, 이미지 업데이트 확인·적용(실패 시 되돌리기), appdata 백업. 남은 것은 §8
- 관련: [design-cache-pool.md](design-cache-pool.md) (저장 위치, SSD 수명, 백업), [design-snapraid-backend.md](design-snapraid-backend.md) (패리티와 자주 바뀌는 파일), [design-shares.md](design-shares.md) (nobody:users 소유권), [design-os-image.md](design-os-image.md) (RAM OS, 가볍고 빠르게)

## 1. 목표

- **단일 컨테이너**(웹 화면에서 이미지·포트·폴더만 고르는 방식)와 **Compose 스택**(사용자가 `compose.yaml` 을 그대로 붙여넣는 방식)을 모두 지원한다.
- 처음 쓰는 사람은 앱 카탈로그에서 고르기만 하고, 익숙한 사람은 기존 compose 파일을 그대로 가져온다.
- **가볍고 빠르게:** 앱이 하나도 없으면 Docker 엔진도 돌지 않는다.

## 2. 핵심 결정

| 항목 | 결정 | 이유 |
|---|---|---|
| 내부 모델 | **모든 앱 = Compose 프로젝트 하나.** 단일 컨테이너 화면도 서비스 1개짜리 compose 파일을 만든다 | 관리 방식이 하나로 통일된다. 시작·정지·업데이트·로그가 모두 `docker compose -p <앱>` 하나로 처리되고, 단일 컨테이너 앱을 나중에 compose 로 열어 고칠 수 있다 |
| 엔진 | Debian 13 패키지 `docker.io` 26.1.5 + `docker-compose` 2.26.1 (Compose v2). + `docker-cli` (SSH 에서 `sudo docker ps` 같은 명령을 쓰는 사용자가 많다, 2026-12-05 추가). openraidd 자신은 CLI 를 쓰지 않는다 — Compose 는 단독 실행(`/usr/bin/docker-compose`), 나머지는 Engine API. `ctr`·v1 shim 은 이미지에서 뺀다 | 보안 업데이트가 OS 이미지 업데이트(§design-os-image 6)와 같은 흐름. 외부 저장소 키 관리 불필요 |
| 엔진 기동 | dockerd·containerd 는 **앱이 있을 때만** openraidd 가 켠다. 어레이 시작 뒤 → 앱 시작, 앱 정지 → 어레이 정지 (기존 AfterStart/BeforeStop 훅) | RAM·CPU 절약. 데이터 경로가 어레이에 있어 순서가 중요 |
| 상태 조회 | `/var/run/docker.sock` 에 **Docker Engine API 를 HTTP 로 직접** (Go 표준 라이브러리) | Docker SDK 의존성(수십 MB 모듈) 없이 목록·상태·CPU/메모리·로그. Compose 동작(up/down/pull)만 CLI 사용 |
| compose 파일 위치 | `/boot/config/apps/<앱>/compose.yaml` (+ `.env`) | 작은 텍스트라 USB 에 둬도 쓰기가 드물다. 설정 백업에 앱 정의가 같이 들어가고, 어레이를 바꿔도 앱 목록이 남는다 |
| Docker 데이터 (이미지·레이어) | **캐시 풀(SSD)** 이 있으면 거기, 없으면 고른 데이터 디스크 하나에 **직접** (`/mnt/diskN/system/docker`) — mergerfs 풀 경로는 쓰지 않음 | overlay2 는 FUSE(mergerfs) 위에서 동작하지 않거나 매우 느리다 |
| 앱 설정 데이터 (`appdata`) | 기본 `/mnt/cache/appdata/<앱>` (캐시 풀). 캐시가 없으면 데이터 디스크 하나에 직접 | 아래 §3 |
| 패리티 | Docker 데이터·appdata 는 **SnapRAID 에서 제외**, 대신 **appdata 정기 백업**(앱을 잠깐 멈추고 어레이로 복사, 기본 매주) | 계속 바뀌는 데이터가 패리티에 섞이면 다른 디스크 파일의 복구까지 망친다 (VM 에서 확인한 실제 사례). 백업본은 패리티로 보호됨 |
| 파일 소유자 | 템플릿 기본 `PUID=65534`, `PGID=100` (nobody:users) | 공유 폴더(SMB)와 소유자가 같아 앱이 만든 파일을 공유에서 바로 고칠 수 있다 |
| PUID 를 모르는 이미지 | "공유 계정으로 실행" = `user: "${PUID}:${PGID}"`, `/dev/dri` 를 쓰면 `group_add: ["${RENDER_GID}"]` (openraidd 가 채움). 켜고 저장하면 앱을 멈추고 그 컨테이너의 앱 폴더에서 root 소유를 nobody:users 로 바꾼 뒤 시작 | root 로 공유에 쓰면 Windows 에서 못 지우는 파일이 생긴다. 계정 설정 없이 공유에 쓰는 앱은 저장할 때 경고. linuxserver 이미지는 root 로 시작해 스스로 바꾸므로 체크박스를 보이지 않음 |
| 스스로 실패하는 앱 | 2분마다 봐서 두 번 연속이면 알림과 목록에 이유·마지막 로그 (`internal/apps/trouble.go`) | 계속 죽는 앱이 "꺼짐"으로만 보였다. 사용자가 끈 앱, 정상 종료(0)는 제외 |
| 없어진 공유 폴더 | 앱을 켜기 전에 nobody:users 로 만든다 (풀이 마운트됐을 때만) | Docker 가 root 로 만들어 Windows 에서 쓸 수 없었다 |
| 로그 | daemon.json: `log-driver json-file`, `max-size 10m`, `max-file 3` | 로그가 디스크를 채우지 않게 |
| 재시작 | daemon.json 에 `live-restore` **쓰지 않음** | live-restore 면 dockerd 를 멈춰도 컨테이너가 살아 있어 어레이를 내릴 수 없다. openraidd 재시작은 dockerd 와 무관하고 dockerd 는 OS 업데이트(재부팅) 때만 바뀌므로 얻는 것이 없다 |
| 네트워크 | 기본 bridge + 포트 매핑. 고급: host, macvlan(컨테이너가 LAN IP 를 직접 받음) | 처음엔 단순하게. 포트 충돌 검사: 관리 화면(설정의 listen/tls_listen, 80/443), 445(SMB), 22(SSH), 다른 앱이 쓰는 포트. **방화벽:** 앱 포트는 DNAT 라 input 이 아닌 forward 를 지나므로 openraid 테이블의 forward 체인에서 `ct status dnat` 연결을 LAN 출발만 허용 (공유기 포트포워딩으로 열어도 밖에서는 안 닿음) |
| 업데이트 | 하루 한 번 레지스트리에서 이미지 digest 만 비교 → "업데이트 있음" 표시. 적용은 사용자가 (앱별 자동 업데이트 선택 가능) | 자동 업데이트가 앱을 깨뜨리는 사고 방지. 적용 = pull → 재생성, 실패하면 이전 이미지로 되돌리기 |
| 카탈로그 | 커뮤니티 저장소의 compose 템플릿 (변수: 포트, 폴더, PUID/PGID, 시간대). 나중에 Unraid 템플릿(XML) 가져오기 | 템플릿도 compose 라 내부 모델과 같다 |

## 3. 저장 위치와 디스크 대기 모드

```
/mnt/cache/                 캐시 풀 (SSD, 패리티 없음) — 없으면 /mnt/diskN 하나에 직접
  system/docker/            Docker 이미지·레이어 (data-root)
  appdata/<앱>/             앱 설정·DB (Plex 메타데이터, Immich DB …)
/mnt/user/<공유>/           미디어·사진 등 큰 파일 → 패리티 보호, 앱에는 필요한 폴더만 연결
/mnt/user/backups/appdata/  appdata 정기 백업 (패리티 보호)
/boot/config/apps/<앱>/     compose.yaml, .env
```

- **compose 프로젝트 폴더 = 그 앱의 appdata 폴더.** compose 파일은 USB 에 있지만 `./config` 같은 상대 경로는 `/mnt/cache/appdata/<앱>/config` 가 된다 (USB 에 데이터가 쌓이는 일 없음). 변수 `APPDATA`, `PUID`(65534), `PGID`(100), `TZ` 는 openraidd 가 채워 주고, 사용자의 `.env` 가 우선
- 캐시가 없으면 Docker 데이터와 appdata 는 `/mnt/disk1/system/docker`, `/mnt/disk1/system/appdata` — `system/` 은 SnapRAID 에서 제외. 캐시를 나중에 만들면 data-root 가 캐시로 바뀌어 이미지는 다시 받는다. 데이터 디스크에 남은 앱 폴더는 Docker 설정의 "SSD 로 옮기기" 로 옮긴다 (2026-12-16): 실행 중인 앱을 잠깐 멈추고 앱마다 `rsync -aHAX` 로 복사한 뒤 성공한 것만 예전 폴더를 지운다. SSD 에 이미 생긴 폴더는 `<앱>.before-move` 로 남긴다. 예전 Docker data-root(`/mnt/disk1/system/docker`)는 이름 있는 볼륨이 있을 수 있어 지우지 않는다
- 캐시가 설정돼 있는데 연결되지 않았으면 엔진을 켜지 않는다 (대시보드 경고)
- appdata 를 HDD 에 두면 앱이 계속 읽고 써서 디스크가 잠들지 못한다 → **SSD 캐시 풀을 강하게 권장**. 캐시 풀(ROADMAP 3단계)이 Docker 의 선행 작업
- 앱에 연결할 수 있는 폴더는 `/mnt/user/<공유>`, `/mnt/cache/appdata/<앱>` 로 제한 (`/`, `/boot`, `/etc` 연결은 경고 후 고급 모드에서만)

## 4. 화면 (2026-12-04 개편)

Unraid 의 구성을 따르되, 처음 쓰는 사람은 기본값만으로 설치할 수 있게 한다.

- **내 앱** (`/apps`): 표 한 줄에 앱 하나 (버전, 접속 포트, 폴더, 사용량, 자동 시작, 켜진 시간). 앱을 누르면 메뉴: 열기, 터미널, 로그, 정지/시작, 다시 시작, 편집, 새 이미지 받기, 지우기
- **앱 스토어** (`/apps/store`): LinuxServer 공개 API 의 목록(약 200개, 하루 한 번 받음). 한글 이름·설명·아이콘은 `web/src/lib/store-names.json`. 없는 앱은 Docker Hub 검색, 또는 이미지 주소 붙여넣기. Unraid 의 앱 목록(AppFeed)은 사용 허가가 없어 쓰지 않는다
- **설치·편집** (`/apps/new`): 칸은 목록 또는 이미지 자체의 정보(레지스트리의 config: 포트, 볼륨)로 미리 채운다. 빈 포트를 고르고, 목록에 적힌 예시 비밀번호는 쓰지 않는다. 경고가 있을 때만 체크박스로 확인. 폼으로 만든 앱은 다시 폼으로 열리고, 폼이 잃어버릴 내용이 있는 compose 파일은 compose 편집기로 열린다 (`internal/apps/form.go`)
- **컨테이너 추가** (2026-12-05): 설치 설정에서 앱에 컨테이너를 더한다 (VPN gluetun, MariaDB, PostgreSQL, Redis, 직접 입력). 연결은 둘 중 하나: "모든 통신이 거침" 은 앱을 `network_mode: "service:<추가한 것>"` 으로 바꾸고 앱의 포트를 그 컨테이너로 옮긴다 (VPN 이 꺼지면 앱도 인터넷이 없다). "이름으로 찾아감" 은 `depends_on` 만 넣는다. compose 파일 하나에 서비스 여럿이고, 폼은 앱 자신의 서비스를 맨 앞에 둔다. 다른 컨테이너를 거치는 서비스는 포트를 열 수 없다 (`internal/apps/form.go`). VM 시험: `scripts/vm/e2e-apps-vpn.sh`
- **다른 앱의 컨테이너를 거치기** (2026-12-16, Unraid 의 "Container:" 네트워크): 이미 설치된 VPN(gluetun) 같은 다른 앱의 컨테이너 네트워크를 같이 쓴다 (`network_mode: "container:<이름>"`). 그 앱의 포트는 거치는 컨테이너가 열어야 해서, 설치 화면이 아직 안 열린 포트를 보여 주고 "그 앱에 열기" 를 누르면 그 앱의 compose 파일 `ports` 에 줄을 더한다 (주석 등 나머지는 그대로, `internal/apps/joins.go`). 앱이 쓰는 포트는 `x-openraid.ports` 에 적어 목록이 웹 화면 주소를 안다. 거치는 컨테이너가 다시 만들어지거나 다시 시작되면(설정 변경, 업데이트, 백업) 그 컨테이너를 쓰는 앱을 `up -d --force-recreate` 로 다시 붙이고, 어레이 시작 때는 거치는 앱을 먼저 켠다
- **LAN 에 직접 연결** (2026-12-16, Unraid 의 br0): Docker 설정에서 켜면 NAS 포트 위에 macvlan 네트워크 `lan` 을 만든다 (`config.yaml` 의 `apps.lan`: parent, subnet, gateway, range). 앱 설치 화면의 네트워크에서 "공유기에서 자기 주소 받기" 를 고르고 범위 안의 주소를 적는다 (빈 주소 단추). 앱은 그 주소의 모든 포트로 바로 접속되고 NAS 방화벽을 거치지 않는다. macvlan 이라 NAS 자신과 NAS 의 다른 앱에서는 그 주소로 접속할 수 없다 (Unraid 도 같음). 쓰는 앱이 켜져 있으면 범위를 바꾸지 않고 그렇게 알린다. 범위는 공유기 DHCP 범위 밖이어야 한다
- **앱끼리 이름으로 찾기** (2026-12-16, Unraid 의 사용자 네트워크): Docker 를 켤 때 공용 bridge 네트워크 `openraid` 를 만든다. 설치 화면에서 "다른 앱이 이름으로 이 앱을 찾을 수 있게" 를 켠 앱끼리는 컨테이너 이름으로 접속한다 (역방향 프록시, 데이터베이스). 앱 전용 네트워크도 그대로 쓴다
- **앱 목록 정렬** (2026-12-31): 표 제목이나 선택 상자로 정한다. 값이 없는 앱(멈춘 앱의 CPU 등)은 방향과 관계없이 맨 아래. 브라우저의 localStorage 에 기억한다. 표에 마우스가 있거나 메뉴가 열려 있는 동안에는 순서를 바꾸지 않는다(다른 앱을 잘못 누르지 않게)
- **앱별 고급 설정** (2026-12-16, Unraid 와 같게): 설치 화면의 "고급 보기" 에서 CPU 고정(`cpuset`, CPU 마다 체크), 메모리 제한(`mem_limit`), 웹 화면 주소(`x-openraid.webui`, Unraid 템플릿 형식 `http://[IP]:[PORT:8080]/경로`), 먼저 켤 앱(`x-openraid.after`), 시작 후 대기(`x-openraid.delay`, 초)를 정한다. NAS 를 켤 때 거치는 앱과 먼저 켤 앱을 먼저 켜고, 앱마다 대기한다. 앱 목록은 일시 정지/계속(`compose pause`/`unpause`)과 상태 검사(healthcheck) 결과(정상, 이상 있음, 확인 중)를 보여 준다
- **백업에서 되돌리기** (2026-12-16, Unraid 의 CA Backup/Restore): 앱 메뉴 "백업에서 되돌리기…" 에서 백업 시각을 고르고 체크하면, 앱을 멈추고 지금 앱 폴더를 `<앱>.before-restore` 로 옮긴 뒤(이전 것은 바뀜) 백업을 복사하고, 켜져 있었으면 다시 켠다. 복사가 실패하면 폴더를 원래대로 둔다
- **앱별 자동 업데이트** (2026-12-16, Unraid 의 CA Auto Update): 앱 메뉴에서 앱마다 켜고 끈다 (USB 의 `update-auto` / `update-manual` 표시). 정하지 않은 앱은 Docker 설정의 "자동으로 업데이트" 를 따른다
- **Unraid 템플릿 가져오기** (2026-12-16): 설치 화면의 "Unraid 템플릿…" 으로 .xml 을 열거나 compose 칸에 붙여 넣고 "UI 설정" 을 누르면 이미지, 포트, 폴더, 변수, 장치, 네트워크(bridge/host/br0/container:), CPUset, WebUI, 추가 매개변수 중 --memory/--shm-size/--hostname/--cap-add/--security-opt/--device 를 옮긴다. `/mnt/user/appdata/<앱>` 은 앱 폴더(`./config`)로 바꾸고, 옮기지 못한 매개변수는 알린다 (`web/src/lib/unraid.ts`)
- **Docker 설정** (`/apps/settings`): Docker 끄기, 업데이트 확인·자동 적용, 백업, 저장 공간 정리, GitHub 로그인. 바꾸면 바로 저장
- **자동 시작:** 앱 폴더의 `manual` 파일이 있으면 어레이와 같이 시작하지 않는다. `stopped` 는 지금 정지 상태라는 표시 (방화벽, openraidd 만 다시 시작했을 때)
- **`x-openraid`:** `ports` (host 네트워크 앱의 포트), `https: true` (앱의 웹 화면이 HTTPS)
- **터미널:** Engine API exec 를 WebSocket 으로 중계, xterm.js 는 열 때만 받음. GET 이지만 로그인한 사용자만

## 5. API (초안)

| 요청 | 설명 |
|---|---|
| `GET /api/v1/apps` | 앱(프로젝트) 목록 + 컨테이너 상태 (지금은 mock) |
| `POST /api/v1/apps` `{name, compose, env}` | 앱 만들기 (검사 후 USB 저장 → up) |
| `PUT /api/v1/apps/{name}` | compose 바꾸기 → 재생성 |
| `POST /api/v1/apps/{name}/start` · `stop` · `restart` | |
| `POST /api/v1/apps/{name}/update` | pull → 재생성 (Job) |
| `GET /api/v1/apps/{name}/logs?tail=200` | |
| `DELETE /api/v1/apps/{name}` | 계획을 거쳐 실행 |

## 6. 구현 순서

1. ~~캐시 풀(SSD 1개 또는 btrfs RAID1 2개) — 선행~~ 완료
2. ~~엔진: 패키지, daemon.json, data-root 위치, 앱이 있을 때만 켜기, 어레이 시작/정지 순서~~ 완료
3. ~~Engine API 로 목록·상태·CPU·메모리 (mock 대체), 로그(compose logs)~~ 완료
4. ~~compose 앱 만들기·편집·삭제, 포트 충돌·위험 항목 검사, 이미지 업데이트 확인·적용~~ 완료
5. ~~간단 폼 → compose 생성~~ 완료 (브라우저에서 compose 를 만들어 편집기에 넣음 — 사용자가 결과를 보고 고칠 수 있게)
6. ~~appdata 백업 스케줄~~ 완료. SnapRAID 제외는 처음부터 `system/` 이라 따로 추가할 것 없음
7. 카탈로그: 내장 8개를 만들었다가 2026-12-04 에 뺐다 (지금은 앱 스토어, §4)

## 7a. 구현 메모

- **CPU·메모리:** Engine API stats 는 컨테이너마다 1초쯤 걸려, 목록은 마지막 값을 보여 주고 10초보다 오래되면 뒤에서 다시 잰다. CPU 는 서버 전체 대비 %, 메모리는 page cache(`inactive_file`) 를 뺀 값 (docker stats 와 같음)
- **업데이트 확인:** `apps.update_check` (기본 매일 03:30) 와 "업데이트 확인" 버튼. dockerd 의 `/distribution/<이미지>/json` 으로 레지스트리의 digest 만 받아 로컬 이미지의 RepoDigests 와 비교 (내려받지 않음, 레지스트리 로그인도 dockerd 가 처리). `@sha256:` 고정 이미지와 `${변수}` 이미지는 건너뜀
- **업데이트 적용:** 이전 이미지 ID 기억 → `pull` → `up -d` → 15초 뒤 모든 컨테이너가 running 인지 확인. 아니면 이전 ID 에 원래 이름(tag)을 다시 붙이고 `up -d` 로 되돌림. 받기 실패면 앱은 그대로. 다른 앱의 네트워크를 거치는 앱(`container:`)이 함께 업데이트되면 받기는 동시에, 컨테이너 바꾸기는 차례로: 거쳐 가는 앱(VPN)이 먼저이고 나머지는 기다린다 (`internal/apps/hold.go`; 다시 시작·백업·편집 같은 다른 작업도 같은 앱을 동시에 바꾸지 않음)
- **백업:** 기본 매주 월 04:00 (`apps.backup`, cron 또는 off), 앱마다 4개 보관 (`apps.backup_keep`). 작업(Job)으로 실행 — 하단 상태 바에 보이고, 동기화 중이면 건너뜀. 실행 중인 앱은 잠깐 멈추고(DB 를 쓰는 중에 복사하지 않게) `rsync -a --delete` 로 `/mnt/user/backups/appdata/<앱>/<날짜-시각>/` 에 복사한 뒤 다시 시작. 실패한 복사본은 지움. 증분(하드링크) 백업은 mergerfs 에서 디스크를 넘나들면 안 돼 쓰지 않음

## 8. 남은 것

- 앱 폴더(appdata) 위치 바꾸기, 앱 로그 크기 바꾸기 (지금은 컨테이너마다 30 MB)
- 앱별 자동 업데이트 선택, 백업에서 되돌리기 화면
- Docker 를 systemd-sysext 로 분리 (이미지 크기)

## 9. Unraid 와의 차이 (2026-12-16 점검, 메우는 순서)

| Unraid | OpenRAID | 상태 |
|---|---|---|
| 네트워크 Container:<이름> (VPN 거치기) | 다른 앱의 컨테이너 거치기 | 구현 (2026-12-16) |
| 네트워크 br0 (컨테이너가 LAN IP 를 직접 받음, macvlan/ipvlan) | LAN 에 직접 연결 (macvlan) | 구현 (2026-12-16) |
| 사용자 네트워크 (앱끼리 이름으로 찾기) | 공용 네트워크 openraid | 구현 (2026-12-16) |
| 시작 순서·대기 시간 | 먼저 켤 앱, 시작 후 대기 | 구현 (2026-12-16) |
| CPU 고정·메모리 제한·추가 매개변수 | CPU 고정, 메모리 제한 (나머지는 compose 편집) | 구현 (2026-12-16) |
| 일시 정지, 상태 검사(healthcheck) 표시 | 같음 | 구현 (2026-12-16) |
| WebUI 주소 직접 지정 (경로 포함) | 웹 화면 주소 | 구현 (2026-12-16) |
| 백업 복원, 앱별 자동 업데이트 | 같음 | 구현 (2026-12-16) |
| 템플릿(XML) 가져오기 | 같음 | 구현 (2026-12-16) |

## 7. 확인할 것 (구현 때)

- Debian 13 의 compose v2 패키지 이름·버전, `docker compose` 플러그인 경로
- RAM OS 에서 `/var/lib/docker` 대신 data-root 를 디스크로 돌렸을 때 부팅 순서 (어레이 마운트 전 dockerd 기동 금지)
- ~~이미지 크기 증가분~~ 측정: rootfs.squashfs 265 MB → 340 MB (+75 MB, RAM 에도 그만큼). 처음엔 +91 MB, `ctr`·v1 shim 제거로 줄임. 더 줄이려면 Docker 를 systemd-sysext 로 분리해 앱이 있을 때만 RAM 에 올리는 방법이 있다 (나중에 검토)

## ghcr.io (GitHub) 이미지

- 공개 이미지는 `ghcr.io/주인/이름:태그` 로 그냥 쓴다. 설치 폼은 복사한 `docker pull …` 도 받는다.
- 비공개 이미지는 Docker 설정의 "GitHub 로그인". 토큰(classic, `read:packages`)을 GitHub 에 확인한 뒤 부팅 USB 의 `config/docker/config.json` 에 둔다 (Docker 와 같은 형식, `DOCKER_CONFIG`). API 는 토큰을 돌려주지 않고, 설정 백업 파일에도 넣지 않는다.
