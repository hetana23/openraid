**한국어** | [English](README.en.md)

# OpenRAID

크기가 서로 다른 디스크를 묶어 패리티로 보호하고, Docker 앱과 VM 을 돌리는
오픈소스 NAS 운영체제입니다. 모든 관리는 웹 브라우저에서 합니다.

> **상태: 개발 초기, 정식 릴리스 없음.** 가정용 NAS 한 대에서 매일 쓰고 있고, 나머지는
> 가상 머신에서만 시험했습니다([어디서 무엇을 시험했나](#어디서-무엇을-시험했나)).
> 다른 사본이 없는 데이터에는 쓰지 마세요.

![예시 데이터로 본 대시보드](docs/screenshot-dashboard.png)

## 지금 되는 것

- **저장 공간:** SnapRAID 스냅샷 패리티와 mergerfs 풀. 어레이 새로 만들기, 포맷 없이 기존 디스크
  가져오기, 디스크 한 개로 시작하기, 데이터·패리티 디스크 추가, 고장 난 디스크 교체(자동 복구),
  더 큰 디스크로 패리티 옮기기, 손상된 파일을 패리티로 되살리기, 예약 동기화와 검사(파일이 한꺼번에
  많이 바뀌면 멈추는 안전장치 포함)
- **다른 NAS 에서 옮겨 오기:** 디스크 1~2개짜리 시놀로지 SHR 을 그대로 이어 쓰고 두 번째 디스크로
  미러 만들기. 또는 NTFS, exFAT, ext4, xfs, btrfs 디스크, 시놀로지 SHR/Basic 디스크, 켜져 있는
  다른 NAS(네트워크)에서 읽기 전용으로 파일 복사해 오기
- **공유 폴더:** SMB 와 공유 사용자, 휴지통, Time Machine, 선택 사항으로 NFS. 집 안 네트워크에서만
  접속되고 Windows 와 macOS 의 네트워크 목록에 나타남. 앱이 잘못된 소유자로 만든 파일은 매일 자동으로 고침
- **SSD 캐시 풀:** SSD 한 개, 또는 두 개를 btrfs 미러로 묶어 `/mnt/cache` 로 사용. 앱·VM 데이터와
  빠른 공유 폴더용. SSD 수명과 하루 쓰기량 경고, 매주 TRIM
- **Docker 앱:** 앱 스토어, 간단한 입력 화면, Compose 파일 붙여넣기, Unraid 템플릿으로 설치. 포트 충돌과
  위험한 설정을 미리 검사. 업데이트 진행률 표시, 새 버전이 시작되지 않으면 이전 버전으로 되돌림.
  웹 터미널, 로그, 앱 폴더 예약 백업과 복원. Docker 엔진은 앱이 있을 때만 실행
- **VM:** QEMU/KVM, 웹 콘솔, 집 네트워크 연결(브리지), 스냅샷과 복제, 공유 폴더 연결, TPM, CPU 고정,
  PCI/USB 장치 연결
- **백업:** 다른 NAS 로 보내거나 받아 오는 예약 복사(SMB), 설정 전체를 파일 하나로 백업하고 복원
- **시스템:** USB 로 부팅해 RAM 에서 실행, 서명된 A/B 업데이트와 자동·수동 되돌리기, 웹 로그인과 복구 키,
  HTTPS(자체 인증서 또는 Let's Encrypt), 집 안 네트워크만 여는 방화벽, SSH, UPS, 녹화와 내려받기가
  끝나기를 기다리는 예약 전원 끄기·켜기, 사용자 스크립트, 알림(메일, 텔레그램, 디스코드, 웹훅)
- **스스로 회복:** 끊긴 풀, 꺼진 파일 공유, 멈춘 관리 프로그램을 자동으로 다시 켜고, 서버 전체가 멈추면
  메인보드의 워치독이 다시 시작함

**아직 없는 것:** 실시간 패리티(NonRAID), VM 예약 백업, btrfs 데이터 디스크의 정기 검사, Secure Boot,
영어 화면

## 어디서 무엇을 시험했나

| | 실제 NAS | VM 에서만 |
|---|---|---|
| 시스템 | USB 부팅, A/B·온라인 업데이트, 되돌리기, 예약 전원, 워치독 켜짐 확인 | 멈춘 뒤 워치독으로 다시 시작, UPS(모의), 랜 포트 묶기 |
| 저장 공간 | 시놀로지 SHR 디스크 1개 이어쓰기, SSD 1개 캐시 풀 | SnapRAID 패리티, 디스크 복구, 패리티 옮기기, 가져오기, 미러, SSD 2개 풀 |
| 공유와 앱 | SMB, Docker 앱과 업데이트 | NFS, 백업 작업 |
| VM | 만들기와 편집 | 평소에 VM 돌리기, PCI/USB 장치 연결(실제 그래픽카드는 아직) |

실제 상대와 아직 시험하지 않은 것: Mac 의 Time Machine, 켜져 있는 다른 NAS 에서 복사해 오기, 알림 서비스별 실제 전송.

디스크 뽑기, 정전, 용량 부족, 서비스 멈춤 같은 고장 60여 가지를 VM 에서 일부러 만들어 시험합니다:
[docs/ko/fault-tests.md](docs/ko/fault-tests.md)

## 목표

- **아무 디스크나 섞어 쓰기.** 크기가 달라도 되고 하나씩 늘릴 수 있습니다. 디스크마다 자기 파일시스템이
  있어서, 패리티 수보다 많은 디스크를 잃어도 *전부* 잃지는 않습니다.
- **패리티 방식 고르기.** 지금은 예약 스냅샷(SnapRAID), 실시간(NonRAID)은 예정입니다.
- **가볍고 빠르게.** RAM 에서 도는 작은 이미지, Go 프로그램 하나, 정적 웹 화면. 쓰지 않는 기능의
  서비스는 켜지 않습니다.
- **기본이 안전하게.** 지우는 작업은 무엇이 바뀌고 어떤 디스크가 지워지는지 먼저 보여 주고 확인을 받습니다.
- **설정은 파일로.** 설정은 부팅 USB 의 읽기 쉬운 파일에 있어 버전 관리하고 옮길 수 있습니다.
- **API 먼저.** 웹 화면, `openraid` 명령, 직접 만든 스크립트가 같은 REST API 를 씁니다.
- **정말로 무료.** AGPL-3.0. 가입도 구독도 기능 제한도 없습니다.

## 저장소 구성

```
cmd/openraidd/      시스템 데몬: REST API 와 웹 화면 제공
cmd/openraid/       명령줄 도구
cmd/frsign/         업데이트 서명 키와 서명
internal/api/       HTTP 처리 (/api/v1/...)
internal/storage/   저장 방식: snapraid/, host/ (어레이 없음), mock/ (예시)
internal/apps/      Docker 앱
internal/vms/       가상 머신
internal/shr/       시놀로지 SHR 디스크
internal/…          설정, 로그인, 공유, 알림, 업데이트, 전원, 백업 작업 등
web/                SvelteKit 웹 화면 (정적 파일로 빌드)
image/              Debian OS 이미지 (mkosi) 와 USB 부팅 구성
scripts/            USB 이미지, 릴리스, create-usb.sh, VM 시험 (scripts/vm/)
docs/               구조, 로드맵, 개발 방법, 설계 문서 (docs/ko/)
```

- 실제 PC 에 설치하기: [docs/ko/install.md](docs/ko/install.md)
- 한 일과 할 일: [docs/ROADMAP.md](docs/ROADMAP.md)
- 개발에 참여하기: [CONTRIBUTING.md](CONTRIBUTING.md)
- 전체 구조: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)

## 개발 환경에서 바로 실행

Go 1.26 이상과 Node.js 22 이상이 필요합니다. 자세한 내용: [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)

```bash
make run          # 웹 화면과 프로그램을 빌드하고 예시 디스크로 실행
# 브라우저에서 http://localhost:8080
./bin/openraid status
./bin/openraid disks
```

## 라이선스

[AGPL-3.0](LICENSE)
