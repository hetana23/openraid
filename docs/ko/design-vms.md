# 가상머신 (성능 중심)

- 상태: **구현 중** (2026-12-03) — 패키지와 KVM 동작 확인(중첩 가상화 VM). 성능 수치는 목표이며 실제 하드웨어에서 측정해 확정
- 관련: [design-cache-pool.md](design-cache-pool.md) (VM 디스크 위치, SSD 수명, 백업), [design-docker.md](design-docker.md) (캐시 풀, 패리티 제외), [design-os-image.md](design-os-image.md) (부팅 항목·커널 옵션은 USB 의 loader 설정)

## 1. 목표

**VM 이 호스트 성능을 거의 그대로 쓰게 한다.** 게임용 Windows VM(GPU 패스스루), 작업용 Linux VM, 홈 서버 VM 이 대상이다.

| 항목 | 목표 (베어메탈 대비, 실측으로 확정) |
|---|---|
| CPU (고정 코어) | 95% 이상 |
| 디스크 (NVMe 통째 패스스루) | 95% 이상 |
| 디스크 (SSD 위 raw 이미지, virtio) | 80% 이상 |
| GPU 패스스루 | 95% 이상 |
| 네트워크 (virtio + vhost) | 회선 속도 |

호스트(NAS)에는 최소한만 남긴다: 기본 **1코어(+하이퍼스레드 짝) + 2GB RAM**. 사용자가 그보다 더 주려고 하면 경고하되 막지는 않는다.

## 2. 핵심 결정

| 항목 | 결정 | 이유 |
|---|---|---|
| 하이퍼바이저 | **KVM + QEMU** | 리눅스 표준, 패스스루·성능 기능이 가장 성숙 |
| 관리 계층 | **QEMU 를 openraidd 가 직접 실행** (VM 마다 systemd 임시 유닛, QMP 소켓으로 제어). ~~libvirt~~ | libvirt 는 상주 데몬·전용 계정·`/etc` 설정이 따라온다. CPU 고정·hugepages·VFIO·TPM·OVMF 는 모두 QEMU 옵션이라 없어도 된다. VM 이 없으면 도는 것이 없다 |
| VM 정의 저장 | `/boot/config/vms/<이름>.yaml` | RAM OS. 설정 백업에 VM 정의가 포함. 작고 드물게 바뀜 |
| VM 영구 상태 | UEFI 변수(NVRAM)·TPM 상태는 **캐시 풀의 `system/libvirt/<VM>/`** | VM 이 켜질 때마다 바뀌는 파일이라 USB(쓰기 최소화)에도, 어레이(패리티)에도 두지 않는다. VM 백업에 같이 들어간다 |
| 기본 공유 | 캐시를 만들 때 **`domains`**(VM 디스크), **`isos`**(설치 ISO·virtio 드라이버), **`system`** 을 캐시 전용 공유로 (design-cache-pool.md §4) | Unraid 와 같은 이름·구조 — 넘어오는 사람에게 익숙. SMB 로 ISO 를 넣을 수 있다 |
| NAS 에 있는 ISO | 공유 폴더(`/mnt/user`, HDD)나 SSD 풀(`/mnt/cache`)의 `.iso` 를 골라 `isos` 에 **심볼릭 링크** 로 추가 (2026-12-07). 복사하지 않고, 목록에서 빼면 링크만 지운다. CD 는 읽기 전용 | 몇 GB 를 브라우저로 다시 올리지 않아도 된다. 원본이 옮겨지면 목록에 "파일 없음" |
| VM 디스크 위치 | ① **디스크·NVMe 통째 패스스루** (최고 성능) ② **`domains` 의 raw 이미지** (기본, 캐시 풀에 직접 — FUSE 우회) ③ qcow2 (스냅샷이 필요할 때만, 느림). VM 마다 위치 바꾸기 가능. **어레이(mergerfs 풀) 금지** | FUSE 위의 VM 디스크는 매우 느리다. Unraid 는 어레이에 둘 수 있되 느릴 뿐이지만, OpenRAID 는 SnapRAID 패리티를 망쳐 **다른 디스크의 복구까지** 실패시키므로 아예 막는다 |
| 시작/정지 | 어레이 시작 → (Docker) → VM. 정지는 ACPI 종료 → 기다림(기본 90초) → 강제 종료. VM 별 자동 시작 | 기존 AfterStart/BeforeStop 훅 |

## 3. 성능 설정

### CPU
- **`host-passthrough`** CPU 모델, 토폴로지(소켓·코어·스레드)를 실제와 맞춤
- **vCPU 고정(pinning):** vCPU 를 실제 코어에 1:1 고정, 하이퍼스레드 짝을 같은 VM 에. 화면은 코어 지도(물리 코어·HT 짝·NUMA 노드)에서 클릭으로 고름
- **emulator·iothread 고정:** QEMU 자체 스레드와 디스크 I/O 스레드는 호스트용 코어로
- **코어 격리(고급):** 커널 옵션 `isolcpus`·`nohz_full`·`rcu_nocbs` 로 VM 코어에서 호스트 작업을 뺀다 — 재부팅 필요, 부팅 USB 의 loader 항목에 저장
- **NUMA:** 여러 소켓/칩렛 CPU 에서 메모리를 같은 노드로 (`numatune strict`)
- VM 실행 중 CPU 주파수 정책을 `performance` 로

### 메모리
- **hugepages:** 1 GiB(가능하면) 또는 2 MiB 페이지. 부팅 때 예약(커널 옵션, 확실) 또는 실행 중 할당(편하지만 조각화로 실패할 수 있음)
- 메모리 잠금(`locked`), **balloon 끔** (성능 VM)
- 호스트용 예약분을 뺀 범위에서만 할당하게 화면이 계산

### 디스크
- **virtio-blk** (또는 virtio-scsi) + **iothread**, `cache=none`, `io=io_uring`(지원 시) 또는 `native`, discard/TRIM 전달
- 통째 패스스루: `/dev/disk/by-id/...` 블록 장치 연결, 또는 NVMe 컨트롤러 자체를 VFIO 로 (가장 빠름)
- 어레이·캐시에 속한 디스크는 패스스루 목록에서 제외 (실수로 데이터 디스크를 VM 에 넘기는 사고 방지)

### 네트워크
- **virtio-net + vhost-net**, 멀티큐(vCPU 수만큼)
- 호스트 NIC 에 **브리지(br0)** 를 만들어 VM 이 공유기에서 직접 IP 를 받게 (기본). NAT 는 선택
- 고급: SR-IOV VF 또는 NIC 통째 VFIO 패스스루

### GPU·USB 패스스루
- **IOMMU 그룹 화면:** 장치별 그룹·드라이버·패스스루 가능 여부 표시. 그룹이 섞인 경우 경고 (ACS override 는 기본 제공하지 않음 — 보안상 위험)
- **VFIO 바인딩:** 고른 장치를 부팅 때 `vfio-pci` 에 묶음 (USB 의 설정 → initrd 단계). 호스트가 쓰는 GPU 는 하나 남기거나, 헤드리스면 전부 넘길 수 있음
- GPU ROM 파일 지정(일부 카드 필요), 오디오 함수 같이 넘기기
- Windows 게임용: Hyper-V enlightenments (relaxed, vapic, spinlocks, stimer, synic, frequencies), `hpet` 끔, `hypervclock`, 필요 시 `kvm hidden`
- USB: 장치 단위(vendor:product) 또는 **USB 컨트롤러 통째**(핫플러그·지연 면에서 좋음)

### 펌웨어·기타
- **OVMF(UEFI) + Secure Boot + swtpm(TPM 2.0)** — Windows 11 템플릿 기본값
- 머신 타입: Q35 기본 (PCIe 패스스루에 유리), i440fx 는 선택
- virtio-win 드라이버 ISO 를 Windows 템플릿에 자동 연결 (`isos` 공유)
- 콘솔: GPU 패스스루가 없으면 noVNC(웹 콘솔, openraidd 가 WebSocket 중계, 비밀번호 선택). 있으면 그 GPU 출력
- Linux VM 화면: VirtIO-GPU(VirGL, 호스트 GPU 를 여러 Linux VM 이 나눠 씀)·QXL 선택. Intel iGPU SR-IOV 로 iGPU 를 여러 VM 에 나누기 (지원 CPU 에서)
- **evdev 패스스루:** 호스트 키보드·마우스를 GPU VM 에 넘기고 단축키로 전환 (게임 VM)
- **게스트 에이전트**(qemu-guest-agent): VM IP 표시, 종료, 백업 전 파일시스템 얼리기

## 4. Unraid 7.4 와 비교

2026-11 기준 최신 기능 릴리스 Unraid 7.4.0 (VM 기능은 7.0~7.3 에서 추가, QEMU 10.2.2 / libvirt 12.2.0 은 7.3). 출처: docs.unraid.net 릴리스 노트 7.0.0·7.3.0·7.4.0, unraid.net 7.1 공지, VM 설정 안내서.

### Unraid 가 가진 것 — OpenRAID 도 갖춘다
| Unraid 기능 | 도입 | OpenRAID |
|---|---|---|
| 기본 공유 `system`/`domains`/`isos`, VM 별 저장 위치 지정 | 7.0 | §2 기본 공유·디스크 위치 |
| VM 복제(clone), 사용자 템플릿(저장·내보내기·가져오기) | 7.0~7.1 | 같음. 복제·템플릿에서 만든 VM 은 **MAC 주소 새로 생성** (Unraid 가 7.3 에서 고친 버그) |
| 스냅샷 (QCOW2, 되돌리기·병합·삭제, 메모리 포함 선택) | 7.0 | 같음 — qcow2 디스크에서만 |
| IOMMU 그룹 화면, 부팅 때 VFIO 바인딩 | 7.x | §3 GPU·USB 패스스루 |
| evdev 패스스루, Intel iGPU SR-IOV, VirGL·QXL | 7.0~7.1 | §3 펌웨어·기타 |
| vdisk SSD 표시·Unmap(TRIM) | 7.0 | **기본으로 켬** (SSD 수명, design-cache-pool.md §6) |
| VM IP·사용량을 대시보드에, 자동 시작 전체 끄기 | 7.0 | 같음 (IP 는 게스트 에이전트) |
| XML 보기, QEMU 명령줄 직접 전달 | 7.0 | XML 편집(검증 통과해야 저장). 명령줄 전달은 고급 모드 |

### Unraid 문서에 없는 것 — OpenRAID 의 차별점: "성능 모드"
Unraid 는 7.1 에서 CPU 고정을 오히려 선택 사항으로 돌렸고, hugepages·코어 격리·NUMA·vhost 멀티큐는 공식 문서에 없다 (사용자가 XML 로 직접). OpenRAID 는 VM 만들기에서 **성능 모드** 하나를 켜면 §3 의 설정을 자동으로 적용한다.

| 성능 모드가 하는 일 | 끄면 |
|---|---|
| 코어 지도에서 HT 짝 단위 vCPU 고정, emulator·iothread 는 호스트 코어로 | OS 가 자동 배정 |
| hugepages, 메모리 잠금, balloon 끔 | 일반 메모리, balloon 가능 |
| NUMA 노드 정렬 (멀티 소켓·칩렛 CPU) | 없음 |
| virtio + iothread, `cache=none`, `io_uring` | virtio 기본값 |
| vhost-net 멀티큐 (vCPU 수) | 큐 1개 |
| 실행 중 CPU 주파수 `performance` | 시스템 기본 |
| (선택) 코어 격리 — 재부팅 필요 안내 | 없음 |

### Unraid 에 없는 것 — 더 넣는 것
- **VM 백업 스케줄:** 게스트 에이전트로 파일시스템을 얼린 뒤 vdisk·XML·NVRAM·TPM 상태를 어레이 `backups` 로 복사 (Unraid 는 "스냅샷은 백업이 아님" 이라고만 안내). design-cache-pool.md §5
- **virtiofs 폴더 공유:** NAS 공유를 Linux VM 에 9p 보다 훨씬 빠르게 연결
- **USB 컨트롤러 통째 패스스루를 권장 경로로:** Unraid 는 USB 장치를 VM 시작 전에만 붙일 수 있다 (핫플러그 없음). 컨트롤러를 넘기면 VM 안에서 핫플러그가 된다
- **성능 점검 화면 + 실측 벤치마크:** §1 목표를 실제 하드웨어에서 확인

### 일부러 다르게 하는 것
- **ACS override 기본 제공 안 함:** Unraid 는 VM 설정에 있다. IOMMU 격리를 깨 보안상 위험하므로 고급 메뉴에서 경고와 함께만
- **어레이에 VM 디스크 금지** (§2)
- **가볍게:** QEMU·OVMF 는 이미지를 수백 MB 키운다 → VM 기능을 켤 때만 받는 **확장 패키지** 로 분리를 검토 (§8)

## 5. 커널·부팅 설정

- IOMMU: Intel `intel_iommu=on iommu=pt`, AMD 는 기본 켜짐 + `iommu=pt`
- hugepages, isolcpus, vfio-pci ids 는 **부팅 USB 의 loader 항목 커널 옵션** 으로 저장 (A/B 두 슬롯 모두). 화면에서 바꾸고 "재부팅 필요" 표시
- 잘못된 옵션으로 부팅이 안 될 때를 대비해 loader 메뉴에 "기본 옵션으로 부팅" 항목을 항상 둔다

## 6. 화면

- **VM 목록:** 상태, IP, CPU·메모리 사용량, 콘솔 열기, 시작/종료/강제 종료/재시작, 복제, 스냅샷, 마지막 백업
- **VM 만들기:** 템플릿(Windows 11, Windows 10, Ubuntu, Debian, 내 템플릿) → **성능 모드** 켜기/끄기 → 코어 지도에서 코어 고르기, 메모리, 디스크(패스스루 / `domains` 이미지 크기 / 위치), GPU·USB·evdev, 네트워크(브리지/NAT) → 미리보기
- **장치:** IOMMU 그룹, VFIO 바인딩(재부팅 필요 표시), GPU ROM, USB 컨트롤러
- **고급:** XML 직접 편집 (libvirt 검증 통과해야 저장)
- **성능 점검:** IOMMU 켜짐, hugepages 예약, 코어 격리 상태, 호스트 예약분 — 빠진 항목 안내

### VM 만들기 세부 설정 (2026-12-18)

사용자 요청: "VM 초기세팅을 세세하게, Unraid 와 비교해 어느 쪽인지 구별할 수 없게". Unraid 의 VM 만들기 화면에 있는 항목을 모두 갖추고, 기본값은 운영체제에 맞게 채운다. 비워 두면 예전과 같은 기본값이라 이전 VM 정의는 그대로 돈다 (`internal/vms/hw.go`).

| Unraid 항목 | OpenRAID |
|---|---|
| 템플릿 (Windows 11/10, Ubuntu, Debian …) | Windows 11·10·Server, Ubuntu, Debian, Fedora, 기타 Linux, 기타 OS(BIOS) — 고르면 아래 값이 채워짐 |
| 이름, 설명, 자동 시작, 만든 뒤 시작 | 같음 |
| CPU 모드 (host passthrough / emulated) | 같음 (`qemu64`) |
| 논리 CPU 를 하나씩 고르기 (코어 지도) | 같음 — 물리 코어·스레드 지도에서 체크, 다른 VM 이 쓰는 스레드 표시. 고르면 그 스레드에 고정 |
| 메모리 | 한 값 (Unraid 의 초기/최대 메모리 balloon 은 없음) |
| 머신 (Q35 / i440fx) | 같음 (i440FX 는 PCI 장치를 포트 없이 연결, TPM 은 TIS) |
| BIOS (OVMF / OVMF TPM / SeaBIOS) | UEFI(OVMF) / BIOS(SeaBIOS), 보안 부팅·TPM 은 각각 켬/끔 |
| Hyper-V | 켬/끔 (Windows 기본 켬) |
| USB 컨트롤러 (2.0 EHCI / 3.0 nec / 3.0 qemu XHCI) | 같음 |
| 설치 ISO, VirtIO 드라이버 ISO, CD 버스 | 같음 (드라이버 ISO: 자동/없음/파일, CD: SATA/USB), 부팅 순서 (디스크 먼저/CD 먼저) |
| 첫 vDisk: 크기, 형식(raw/qcow2), 버스(VirtIO/SCSI/SATA/USB), 위치 | 같음. 위치는 domains 고정 (어레이 금지, §2) |
| vDisk 추가, 실제 디스크 연결 | 8개까지. "PC 의 디스크 통째로": NAS 가 쓰지 않는 디스크만, 한 VM 에만 (udev 규칙으로 kvm 그룹) |
| 공유 폴더 (9p / virtiofs) | virtiofs (virtiofsd 를 nobody:users 로, 공유마다 하나) |
| 그래픽: VNC + 비디오 드라이버, GPU 패스스루 | 웹 콘솔 + VirtIO/표준 VGA/VMware/Cirrus/없음. QXL 은 SPICE 모듈이 이미지에 없어 뺌. GPU 는 실제 장치 연결 |
| 사운드 카드 | ICH9 HD Audio / AC97 (소리는 웹 콘솔로 안 나옴 — 실제 소리는 GPU·USB 오디오) |
| 네트워크: 브리지, MAC, 모델, 카드 추가 | 4개까지, 모델 VirtIO/VirtIO(vhost 없이)/e1000e/e1000/RTL8139/vmxnet3, MAC 직접 입력 |
| USB·기타 PCI 장치 | 같음 (이전부터) |
| XML 보기 | "QEMU 명령줄 보기" (읽기 전용) |

스냅샷·복사는 추가 디스크까지 포함한다 (스냅샷에 그때의 정의 `vm.yaml` 을 같이 저장해 되돌릴 때 디스크 목록·크기를 되돌림). 복사본은 모든 카드의 MAC 을 새로 만들고, 통째로 연결한 디스크와 코어 지정은 뺀다.

확인: 하드웨어 조합 6가지를 이 PC 의 실제 QEMU 로 켜 봄 (`OPENRAID_QEMU_SMOKE`, KVM 없이 TCG). 테스트 VM 안의 VM 시험은 `scripts/vm/e2e-vms-detail.sh`.

### 목록과 상세, 반반 나눈 폼 (2027-01-01)

"난잡하다"는 의견으로 카드 세 장(목록·폼·ISO)과 기본/고급 보기 단추를 없애고 바꿨다.

- **VM 화면**: 왼쪽 목록(+ 새 가상 머신, 설치 ISO), 오른쪽 고른 것 하나. 켜진 VM 은 지금 화면이 4초마다 그림으로 보이고(`GET /api/v1/vms/{name}/screen`, QEMU `screendump`), 누르면 콘솔이 열린다. 브라우저 탭이 가려져 있으면 묻지 않는다.
- **만들기·편집**: 왼쪽은 만들 PC 그림과 요약, 오른쪽은 입력. 자주 쓰는 것만 펼쳐 두고 나머지는 묶음으로 접는다. 접힌 묶음의 제목에 템플릿과 다르게 바꾼 것을 적는다 (`web/src/lib/vmform.ts` `changes`). 접힌 곳의 값이 잘못되면 그 묶음이 저절로 펼쳐진다.
- **휴대폰**: 목록과 상세를 한 번에 하나씩 보인다. 그림은 얇은 요약 줄이 되고, 만들기 단추는 아래에 고정한다. 누르는 칸은 높이 44px 이상(운영체제 단추·막대·체크박스 제외). 폼의 반반은 창 너비가 아니라 오른쪽 칸의 너비로 정한다(640px).
- 무엇을 보는지는 주소에 있다(`?vm=` `?edit=` `?new` `?iso`) — 휴대폰의 뒤로 가기가 그대로 통한다. 새 VM 에 쓰던 내용은 이 화면 안에서 다른 것을 보고 와도 남는다.
- 화면 그림은 QEMU 가 쓰는 폴더에서 root 인 openraidd 가 읽는다. 그래서 링크는 따라가지 않고 PNG 만 받는다 (`internal/vms/screen.go`).

### Windows 드라이버 자동 넣기 (2027-01-01)

Windows 설치 프로그램에는 VirtIO 드라이버가 없어 디스크가 안 보인다. VM 을 켤 때 virtio-win ISO 에서 설치에 필요한 드라이버 셋(viostor, vioscsi, NetKVM)만 꺼내 2MB 쯤의 CD 를 만들어 하나 더 꽂는다 (`internal/vms/inject.go`, ISO 읽기·쓰기는 `internal/isofs`).

- 드라이버는 `$WinPEDriver$` 폴더에 넣는다. Windows 설치 프로그램이 드라이브마다 이 폴더를 찾아 스스로 읽고, 설치될 Windows 에도 넣는다. 응답 파일(autounattend.xml)은 쓰지 않는다: 사용자 ISO 에 든 것을 덮을 수 있어서다. 사용 조건 동의 같은 질문은 그대로 사용자가 답한다.
- 켜지는 조건: Windows VM, 설치 ISO 가 꽂혀 있음, virtio-win ISO 가 있음, VirtIO·SCSI 디스크나 VirtIO 네트워크를 씀. 새 VM 은 기본 켬, 이 기능 전에 만든 VM 은 그대로(끔).
- 템플릿에 따라 w11 / w10 / 서버(2k25·2k22·2k19 모두, 설치 프로그램이 고름) 폴더를 쓴다.
- CD 는 SATA 자리가 남으면 SATA, 없으면 USB 로 꽂는다. 드라이버를 못 꺼내면 VM 은 CD 없이 켜지고 목록에 이유가 보인다.

확인 (시험 VM 안의 실제 설치 프로그램, 사용 조건 동의 전까지): Windows 10 과 Windows 11 26H2 에서 VirtIO 디스크가 바로 보임. Windows 11 에서 기능을 끄면 안 보임. SCSI 디스크 + USB CD 구성에서도 디스크가 보이고 네트워크가 IP 를 받음. **아직 안 해 본 것:** 끝까지 설치해 부팅하기, Windows Server, 보안 부팅을 켠 상태(Hyper-V 안의 KVM 은 보안 부팅 펌웨어에서 멈춤), 실제 NAS.

## 7. 구현 순서

1. ~~패키지, VM 정의·목록·시작·정지, 만들기 화면, ISO 올리기, 웹 콘솔, NAT 네트워크~~ 완료 (VM 시험)
2. ~~LAN 직접 연결~~ 구현 (설정 › 네트워크에서 포트마다 켬, `lan<MAC 끝 6자리>` 브리지, 90초 확인). 켜기·IP 받기·다른 PC 에서 접속·끄기 VM 시험 통과
3. ~~성능 모드~~ 구현: 물리 코어 단위 vCPU 고정(첫 코어는 NAS), 메모리 잠금. hugepages 예약은 하지 않음 — 투명 hugepages 가 기본으로 켜져 있고, 예약분은 VM 이 꺼져도 남는다. CPU 고정은 VM 시험 통과
4. ~~PCI·USB 장치 연결~~ 구현 (시험 VM 안에서 확인: 소리 장치와 USB 가 게스트에 보이고, 끄면 NAS 로 돌아옴). 실제 GPU 는 실제 PC 에서
5. 복제·템플릿, 스냅샷, VM 백업 스케줄
6. virtiofs, evdev, 코어 격리, 성능 점검 화면과 실측

## 8. 확인할 것 (구현 때)

- Debian 13 libvirt 모듈형 데몬 구성, 소켓 활성화로 VM 없을 때 상주하지 않는지
- RAM OS 에서 libvirt 상태(`/var/lib/libvirt`)를 어디까지 RAM 에 두고 무엇을 캐시의 `system/libvirt` 로 옮길지 (NVRAM·TPM 은 캐시로 결정, §2)
- 캐시 풀이 없을 때 VM 기능을 막을지, 데이터 디스크 하나에 직접 두게 할지
- ~~이미지 크기 증가분~~ 측정: 압축 **+17 MB** (libvirt 없이, 다른 CPU 용 에뮬레이터·펌웨어 제외). 확장 패키지로 분리하지 않고 기본 이미지에 넣는다

## 스냅샷과 복사 (2026-12-16)

- **스냅샷**: 꺼진 VM 만. VM 폴더의 `disk.raw`, `vars.fd`(UEFI), `tpm/` 을 `snapshots/<날짜-시각>/` 에 `cp -a --reflink=auto --sparse=always` 로 복사한다. SSD 풀(XFS)·btrfs 에서는 블록을 공유해 바로 끝나고 바뀐 부분만 자리를 차지한다. 다른 파일 시스템에서는 쓰인 부분만 복사한다. 메모(100자)를 붙일 수 있다
- **되돌리기**: 스냅샷을 `.restoring` 에 다 복사한 뒤에야 지금 파일을 바꾼다. 디스크 크기도 그때로 돌아간다 (설정의 `disk_gb` 를 맞춘다)
- **복사(클론)**: 꺼진 VM 을 새 이름으로 복사한다. 새 MAC 주소, 장치 연결(PCI·USB)과 자동 시작은 빼고, 스냅샷은 복사하지 않는다
- VM 을 디스크와 같이 지우면 스냅샷도 같이 지워진다
