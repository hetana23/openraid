**한국어** | [English](ARCHITECTURE.en.md)

# 구조

```
 Web UI (SvelteKit)     CLI (openraid)     your scripts
          └──────────────────┼──────────────────┘
                     REST API (/api/v1)
                             │
                 openraidd (single Go binary)
   ┌──────────┬──────────────┼─────────────┬───────────┐
 storage    shares          apps          VMs        system
 backends   Samba/NFS   Docker Compose  QEMU/KVM   notify/update
 ├ mock
 ├ host (no array)
 ├ snapraid (+ mergerfs)
 └ nonraid (planned)
                             │
                     /boot/config  ← all settings
```

## 원칙

1. **데몬 하나, API 하나.** 시스템 상태는 모두 `openraidd` 가 관리합니다. 웹 화면과 명령줄 도구는 API 를
   부르기만 하고, API 를 건너뛰고 시스템 도구를 직접 쓰지 않습니다.
2. **바꿔 끼울 수 있는 저장 방식.** `storage.Backend` 가 패리티 기술을 감춥니다. 웹 화면은 디스크, 역할,
   상태, 어레이 요약만 압니다.
3. **설정은 부팅 USB 의 파일.** 원하는 상태를 `/boot/config` 에 둡니다. 시스템은 `openraid.yaml`, 앱은
   앱마다 폴더 하나, VM 은 VM 마다 파일 하나입니다. 데몬이 이를 적용하고, OS 이미지 자체는 읽기 전용입니다.
4. **NAS 에는 Node.js 가 없습니다.** 웹 화면은 정적 파일로 빌드해 `openraidd` 가 제공합니다.
5. **편리함보다 안전.** 되돌릴 수 없는 작업은 *계획 → 미리보기 → 확인 → 적용* 으로 만들어, 무슨 일이
   일어날지 화면에서 늘 먼저 볼 수 있습니다.
6. **가볍고 빠르게.** 이미지의 패키지와 실행하는 서비스는 모두 그만한 이유가 있어야 합니다. 서비스는 그
   기능을 쓸 때만 켜고(공유가 있을 때 SMB, 켰을 때 SSH), 데몬은 정적 바이너리 하나, 웹 화면은 정적
   파일입니다. 오래 걸리는 일(SMART, SnapRAID 상태, 디스크 검색)은 결과를 저장해 두고 써서, 화면 조회가
   디스크를 깨우거나 멈추게 하지 않습니다. 새 기능은 이미지 크기, RAM 사용량, 부팅 시간을 따져 봅니다.
7. **스스로 회복.** 끊긴 풀과 꺼진 파일 공유는 데몬이 고치고, 멈춘 데몬은 systemd 가, 완전히 멈춘 PC 는
   하드웨어 워치독이 다시 시작합니다. 데몬이 다시 시작되는 동안에도 앱과 VM 은 계속 돕니다.

## 돌아가는 환경

- Debian 13 기반. 같은 소스에서 같은 결과가 나오게 mkosi 로 빌드하고, USB 로 부팅해 RAM 에서 실행합니다.
- USB 의 FAT32 파티션 하나에 부팅 파일과 `/boot/config` 가 있습니다.
- 시스템 이미지 두 벌(A/B), 서명된 업데이트, 부팅에 실패하면 자동으로 이전 버전.

설계 문서: [OS 이미지와 RAM 부팅](ko/design-os-image.md),
[SnapRAID + mergerfs](ko/design-snapraid-backend.md), [Docker](ko/design-docker.md),
[VM](ko/design-vms.md), [공유](ko/design-shares.md), [SSD 캐시 풀](ko/design-cache-pool.md),
[옮겨 오기](ko/design-migration.md)
