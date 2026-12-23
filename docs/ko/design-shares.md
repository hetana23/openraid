# 공유 폴더 (SMB)

- 상태: **1단계 구현됨** (2026-11-23, VM 에서 Windows 로 확인)
- 관련: [design-os-image.md](design-os-image.md) §4 (RAM 에서 도는 OS, 설정은 부팅 USB)

## 1. 목표

PC·Mac·휴대폰에서 NAS 의 폴더를 네트워크 드라이브로 연다. 처음 쓰는 사람이 **공유 하나, 사용자 하나** 만 만들면 Windows 탐색기와 macOS Finder 에서 바로 보이고 열려야 한다.

## 2. 핵심 결정

| 항목 | 결정 | 이유 |
|---|---|---|
| 프로토콜 | SMB (Samba). NFS 는 공유마다 선택 (§6.3) | Windows·macOS·휴대폰 모두 기본 지원 |
| 접근 방식 기본값 | **사용자 계정 + 비밀번호** ("비공개") | Windows 10/11 은 게스트(비밀번호 없는) 접속을 기본으로 막는다 (insecure guest logon 차단, 24H2 부터 SMB 서명 필수). 게스트 공유를 기본으로 하면 "안 열려요" 가 첫 경험이 된다 |
| 공개 공유 | 선택 가능 (읽기 전용 / 읽기·쓰기). UI 에 "Windows 에서는 기본 설정으로 열리지 않을 수 있음" 경고 | 미디어 플레이어·TV 처럼 계정 입력이 어려운 기기용 |
| 파일 소유자 | 모든 공유에서 `force user = nobody`, `force group = users`, 파일 0664 / 폴더 0775 | 사용자마다 소유자가 달라 서로 못 고치는 문제를 없앤다 (Unraid 와 같은 방식). 권한은 Samba 의 공유별 사용자 목록으로만 제어 |
| 공유 위치 | **이름과 위치를 나눈다** (2026-12-05). 위치를 비우면 `/mnt/user/<공유 이름>`, 고르면 `/mnt/user` 안의 아무 폴더 (`data/movie` 같은 하위 폴더 포함) | 이름은 Windows 에 보이는 것, 위치는 실제 폴더. 하위 폴더만 따로 공유하거나, 파일을 옮기지 않고 이름만 바꿀 수 있다. 가져오기(copy-in)·시놀로지에서 온 폴더도 그대로 공유 |
| 접속 허용 범위 | 사설망만 (`hosts allow` = 127/8, 10/8, 172.16/12, 192.168/16, fe80::/10, fc00::/7) | 공유기 포트포워딩 실수로 인터넷에 노출돼도 접속 거부. 방화벽(nftables)은 별도 단계 |
| 프로토콜 버전 | SMB2 이상 (`server min protocol = SMB2_10`) | SMB1 은 보안상 금지 |
| 검색 | Windows: wsdd2 (WS-Discovery), macOS: avahi (Bonjour) | 탐색기 "네트워크" 와 Finder 사이드바에 이름이 뜬다. NetBIOS(nmbd)는 끔 |
| macOS | `vfs objects = catia fruit streams_xattr`, `fruit:metadata = stream` | Finder 호환·확장 속성. Time Machine 은 나중 |

## 3. 저장 위치 (RAM OS)

OS 는 매 부팅 이미지 그대로 돌아오므로, 남겨야 하는 것은 부팅 USB 에 둔다.

| 데이터 | 위치 | 비고 |
|---|---|---|
| 공유·사용자 목록 | `/boot/config/openraid.yaml` 의 `shares:`, `share_users:` | 다른 설정과 같은 안전한 저장 (새 파일 → fsync → `.bak` → 교체) |
| 비밀번호 (NT 해시) | `/boot/config/samba/smbpasswd` | Samba 의 smbpasswd 형식. 평문은 어디에도 저장하지 않음. 파일 권한 0600 (FAT32 라 실제로는 마운트 옵션으로 root 전용) |
| `smb.conf` | `/etc/samba/smb.conf` (RAM) | 매 부팅·변경 때 openraid.yaml 로 다시 생성 |
| 리눅스 계정 | RAM (`/etc/passwd`) | Samba 사용자는 리눅스 계정이 있어야 함 → 부팅 때 `useradd --system --no-create-home --shell /usr/sbin/nologin` 으로 다시 만든다. 로그인은 불가 |

## 4. 설정 예

```yaml
share_users:
  - name: alice
  - name: tv            # 미디어 기기용
shares:
  - name: photos
    comment: 가족 사진
    access: private      # private | public-read | public
    users: [alice]       # private 에서 읽기·쓰기 가능한 사용자
    read_users: [tv]     # 읽기만 가능한 사용자
  - name: media
    access: public-read
  - name: movie
    folder: data/movie   # 위치: /mnt/user/data/movie (없으면 /mnt/user/<name>)
    access: private
    users: [alice]
```

## 5. 동작

- 공유 만들기: 이름 검사(글자·숫자·`_-.` , 1–64자, `system`·`homes`·`global` 등 예약어 금지) → `/mnt/user/<이름>` 만들기(nobody:users 0775, 이미 있으면 그대로) → 설정 저장 → `smb.conf` 다시 생성 → `smbcontrol smbd reload-config`
- 위치(`folder`): `/mnt/user` 안의 상대 경로. 숨김 폴더(`.`), `system`, 시놀로지 내부 폴더(`@…`)는 거부하고, 폴더 선택 창은 `#recycle` 도 숨긴다. SSD 풀 공유는 `appdata`·`system`·`domains`·`isos` 금지. 하위 폴더는 상위 폴더가 있어야 만들 수 있고, 나중에 상위 폴더가 없어지면 그 공유만 "없음"으로 보이고 다른 공유는 계속 된다. 저장 위치(어레이/SSD 풀)는 이름과 같은 폴더일 때만 고른다
- 만들기 전 미리 보기 (`GET /api/v1/share-folder?folder=&storage=`): 이미 있는 폴더면 소유자를 바꿀 파일·폴더 수(10만 개까지 셈)와, 폴더가 겹치는 공유(같은 폴더, 안쪽, 바깥쪽)를 보여 준다. 겹침은 막지 않고 경고만 한다
- 이름 바꾸기: 편집에서 이름을 바꾸면 Windows 에 보이는 이름만 바뀌고 폴더는 그대로 (`folder` 에 원래 폴더가 기록된다). 위치와 저장 위치는 만든 뒤에 바꿀 수 없다 (파일이 남겨지므로)
- 공유 지우기: **설정에서만 뺀다. 폴더와 파일은 그대로** (UI 문구로 분명히). 파일 삭제는 사용자가 직접
- 사용자 만들기: 리눅스 계정 → `smbpasswd -a -s` (비밀번호는 stdin 으로만 전달, 명령줄·로그에 남기지 않음). 비밀번호 최소 8자
- 사용자 지우기: 공유 목록에서도 빼고 `smbpasswd -x`
- 가져오기(copy-in)한 파일은 rsync `--chown=nobody:users` 와 같은 권한으로 만든다 → 공유에서 바로 고칠 수 있음
- 어레이가 정지되면 공유 경로가 없으므로 smbd 를 멈추고, 시작되면 다시 켠다 (빈 디렉터리를 공유해 RAM 에 쓰는 일 방지)
- 변경 API 는 다른 쓰기 API 와 같이 이 기기에서만 (`allow_remote_changes` 전까지). 로그인·HTTPS 가 생기면 원격 허용

## 6. VM 에서 확인·배운 것

- Windows 호스트에서 `net use` 로 비공개 공유 접속·쓰기, 틀린 비밀번호 거부(오류 86), 공개 공유는 Windows 가 게스트 접속을 막아 계정 입력을 요구(예상대로 — §2 결정의 근거), 어레이 정지 → smbd 정지, 시작 → 다시 켜짐, 재부팅 후 계정·비밀번호 유지, 비밀번호 변경, 공유 삭제 후 파일 유지
- **이미 있던 폴더**(가져오기·직접 만든 폴더, root 소유 755)를 공유하면 SMB 쓰기가 거부됐다 → 공유를 만들 때 기존 폴더는 백그라운드에서 nobody:users, 폴더 775 / 파일 664(실행 비트 유지)로 정리
- **앱이 root 로 만든 파일**은 SMB(nobody)로 지울 수 없다 (실제 NAS: Jellyfin 의 `.trickplay`) →
  - 매일 05:30(사용량을 재며 디스크가 깨어 있을 때) 모든 공유에서 **root 소유만** nobody:users 로 바꾼다. 다른 계정의 것은 두어야 그 계정으로 도는 앱이 멈추지 않는다. 읽기 전용 파일의 잠금은 풀지 않는다(일부러 잠갔는지 알 수 없다). 바꾼 수는 공유 목록에 보인다
  - "권한 고치기…"(`POST /api/v1/shares/<이름>/fix-owners`)는 지금 바로, 소유자가 누구든 바꾸고, 읽기 전용이면 쓰기 권한도 켠다
  - root·nobody 가 아닌 계정의 파일은 매일 세기만 해서 공유 목록에 보인다
  - 앱·VM 데이터(`appdata`, `system`, `domains`)는 공유돼 있어도 손대지 않는다 (DB 는 소유자가 바뀌면 멈춤). 링크는 따라가지 않고 공유 밖으로 나가지 못한다 (`os.Root`)
- 사용자를 지워도 리눅스 계정이 재부팅 전까지 남아 같은 이름을 다시 만들 수 없었다 → 삭제 때 계정도 지우고, OpenRAID 가 만든 계정(홈 `/nonexistent`, 그룹 users)은 이름 재사용 허용
- Debian 13 에는 `wsdd` 패키지가 없다 → `wsdd2` 사용. 검색 서비스가 실패해도 공유·어레이 정지는 막지 않음

## 6.1 휴지통 (2026-12-16)

- 공유마다 켜고 끈다 (새 공유는 켠 채로 시작). 네트워크(SMB)에서 지운 파일은 Samba `vfs_recycle` 로 그 공유의 `#recycle` 폴더에 폴더 구조째 옮겨진다 (시놀로지와 같은 이름이라 옮겨 온 시놀로지 디스크의 휴지통도 그대로 쓴다). 같은 이름을 두 번 지우면 둘 다 남는다. Office·편집기의 임시 파일(`*.tmp`, `~$*`, `.~lock.*`, `*.swp`)은 바로 지운다
- 보관 기간은 공유마다 (기본 30일, `recycle_days`). 매일 05:15 에 휴지통에 들어간 지(ctime, 옮길 때 바뀐다) 기간이 지난 파일과 빈 폴더를 지운다. 공유 목록의 "휴지통 비우기…" 는 확인 뒤 바로 다 지운다
- NAS 안(앱, SSH)에서 지운 파일은 휴지통에 가지 않는다

## 6.2 Time Machine, 공유별 사용량 (2026-12-16)

- **Time Machine**: 공유마다 켠다 (`time_machine`, 최대 크기 `time_machine_gb`, 0 은 제한 없음). smb.conf 에 `fruit:time machine = yes`(+ `max size`), Mac 이 찾도록 avahi 서비스 파일 `/etc/avahi/services/timemachine.service` 에 `_adisk._tcp` (공유마다 `dkN=adVN=<이름>,adVF=0x82`) 를 쓴다. Time Machine 공유가 없으면 그 파일을 지운다. Time Machine 공유는 휴지통을 끄라고 안내한다
- **사용량**: 매일 05:30 과 어레이 시작 2분 뒤에 공유 폴더마다 파일이 차지한 공간(블록 수)을 더한다. 디스크를 깨우므로 하루 한 번만. 공유 목록에 "사용 N GB" 와 잰 시각을 보여 준다

## 6.3 NFS (2026-12-16)

- 공유마다 `nfs: ro|rw` 로 켠다 (기본 꺼짐). 접속할 수 있는 주소는 `nfs_hosts` (IP·네트워크), 비우면 사설망 전체 (10/8, 172.16/12, 192.168/16)
- NFS 에는 비밀번호가 없어 사용자 권한이 적용되지 않는다. 화면에서 경고한다. 모든 접속을 nobody:users 로 바꿔 (`all_squash`) SMB 의 `force user` 와 같은 소유자로 쓴다
- openraidd 가 `/etc/exports.d/openraid.exports` 를 쓰고 `exportfs -ra`. NFS 공유가 있을 때만 nfs-server 를 켜고, 어레이를 멈출 때 먼저 끈다
- mergerfs(FUSE)는 NFS 가 쓸 장치 번호가 없어 `fsid=` 를 폴더 경로의 해시로 준다 (재시작해도 같아 클라이언트가 끊기지 않음)
- NFSv3 도우미의 포트를 고정해 방화벽이 열 수 있게 한다: 111, 2049, 20048(mountd), 32765(statd), 32768(lockd)
- **NFSv3 만** 쓴다 (`nfs.conf` `[nfsd] vers4=n`). v4 는 서버의 `/` 부터 경로를 찾는데, OpenRAID 의 `/` 는 RAM 위 overlay 라 내보낼 수 없어 "No such file or directory" 로 실패하고, 리눅스 클라이언트는 그때 v3 으로 넘어가지 않는다. v4 를 끄면 클라이언트가 스스로 v3 을 쓴다 (실기기 확인 2026-12-16: 기본 옵션 마운트 → vers=3, 읽기·쓰기, /mnt/user 에서 198MB/s)
- 풀(mergerfs)은 `noforget` 으로 마운트한다 (오래 마운트한 NFS 클라이언트의 "stale file handle" 방지)

## 6.4 디스크 배치 규칙 (2026-12-16)

- 공유마다 새 파일을 둘 데이터 디스크를 고른다 (`disks: [disk2]`, 비우면 자동). 어레이 공유만
- 풀의 기본 생성 정책 mspmfs 는 경로를 따른다: 새 파일은 그 폴더가 이미 있는 디스크로 간다. 그래서 고른 디스크에 공유 폴더를 만들고, 고르지 않은 디스크의 **빈** 공유 폴더는 지운다 (어레이 시작과 공유 변경 때)
- 이미 다른 디스크에 있는 파일은 옮기지 않는다. 그 디스크의 폴더가 비어 있지 않으면 하위 폴더에는 계속 쓰일 수 있다 (화면에서 안내). 고른 디스크가 가득 차면 mspmfs 가 다른 디스크로 넘긴다 (꽉 차서 실패하지 않음)
- 목록의 "어느 디스크에 있는지" 는 적용할 때와 하루 한 번 잰 것만 보여 준다 (목록을 볼 때 디스크를 깨우지 않음)
- 생성 정책을 경로를 따르지 않는 것(mfs 등)으로 바꾸면 규칙은 효과가 없다

## 7. 나중에

- 방화벽(nftables) 기본 정책과 함께 `hosts allow` 정리
