# 외부 드라이브 (클라우드, 읽기 전용)

PikPak 같은 클라우드의 파일을 WebDAV 로 붙여 NAS 의 폴더처럼 봅니다. 코드: `internal/drives`, 화면: 공유폴더 › 외부 드라이브.

## 정한 것

- **읽기 전용.** rclone `--read-only`, Samba `read only`, 앱 볼륨 `ro`. NAS 쪽 실수나 랜섬웨어가 클라우드의 파일을 지우지 못하게 합니다.
- **WebDAV 만.** PikPak 은 유료 회원에게 WebDAV 를 공식 제공합니다(설정 › Access & Integrations › WebDAV). rclone 의 `pikpak` 방식은 비공식이고 로그인 확인(captcha) 문제가 되풀이되어 쓰지 않습니다.
- **풀 밖에 둡니다.** `/mnt/drives/<이름>`. `/mnt/user` 안에 두면 공유 사용량, 소유자 고치기, 백업에 클라우드 파일이 섞입니다.
- **끊기면 폴더가 사라집니다.** 빈 폴더로 보이면 Jellyfin 같은 앱이 "파일이 모두 지워졌다"고 판단할 수 있습니다.

## 구조

- 설정은 `/boot/config/drives/<이름>.yaml`, 비밀번호는 `<이름>.secret`. 비밀번호는 같은 서버 주소(방식·호스트)에만 씁니다. 주소를 다른 서버로 바꾸면 다시 넣어야 합니다.
- 드라이브마다 `openraid-drive-<이름>.service` 가 rclone 으로 마운트합니다. openraidd 를 다시 시작해도 유지되고, rclone 이 죽으면 30초 뒤 다시 붙습니다. 권한은 CAP_SYS_ADMIN 하나, 메모리는 1 GB 까지.
- rclone 설정은 RAM(`/run/openraid/drives`, 0600)에만 있습니다. 명령줄, 로그, API 응답에는 비밀번호가 나오지 않습니다.
- SSD 캐시가 있으면 `/mnt/cache/system/drive-cache` 에 드라이브마다 최대 10 GB, 24시간 보관합니다.
- `/mnt/drives` 는 따로 마운트한 작은 tmpfs(`mnt-drives.mount`)입니다. 라이브 시스템의 루트(overlay)에서는 나중에 붙은 드라이브가 실행 중인 컨테이너에 보이지 않았습니다.
- 앱 볼륨은 `/mnt/drives:/drives:ro,rslave`. `rslave` 가 없거나 드라이브 폴더를 직접 넣으면 다시 연결된 드라이브가 안 보일 수 있어 앱 검사에서 경고합니다.
- 상태는 5분마다, 끊긴 드라이브는 1분마다 확인합니다.
- 설정 백업에는 비밀번호가 들어가지 않습니다. 복원한 뒤 다시 넣습니다.

## 한계

- 서버가 연결만 받고 대답하지 않으면 그 드라이브를 읽는 프로그램은 길게는 80초쯤 기다린 뒤 오류를 받습니다. 다른 공유와 관리 화면은 영향을 받지 않습니다.
- 앱이 영상을 훑어도 클라우드의 월 전송량을 씁니다.
- 시험은 VM 에서 가짜 WebDAV 서버로 했습니다. 실제 PikPak 연결은 아직 확인하지 않았습니다.

시험: `scripts/vm/e2e-drives.sh`, 화면은 `scripts/vm/ui-drives.mjs`.
