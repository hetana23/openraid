**한국어** | [English](DEVELOPMENT.en.md)

# 개발 안내

> **인수인계 기록 (반드시 읽고, 계속 갱신할 것):** [docs/ko/handoff.md](ko/handoff.md) —
> 무엇을 했고, 사용자가 무엇을 요청하고 결정했으며, 다음 할 일이 무엇인지 적혀 있습니다. 작업할 때마다 갱신합니다.

## 준비물

**WSL2 (Ubuntu)** 나 리눅스 PC 에서 개발합니다. 저장소는 `/mnt/c` 아래가 아니라 리눅스
파일시스템(예: `~/projects/openraid`)에 두세요. 그렇지 않으면 빌드가 훨씬 느립니다.

| 도구 | 버전 | 쓰는 곳 |
|---|---|---|
| Go | 1.26 이상 | 데몬과 명령줄 도구 |
| Node.js + npm | 22 이상 | 웹 화면 |
| mkosi, qemu-img, mtools | — | OS 이미지 빌드 (`make image-dev usb-img vhdx`) |
| Hyper-V (Windows) | — | `scripts/vm/` 전체 시험이 쓰는 시험용 VM |

Go 를 `~/.local/go` 에 설치했다면 셸에 경로를 추가합니다.

```bash
export PATH="$HOME/.local/go/bin:$HOME/go/bin:$PATH"
```

## 평소 작업

터미널 두 개를 쓰면 웹 화면은 고치는 대로 반영됩니다.

```bash
make dev-api      # 터미널 1: 예시 디스크로 Go 데몬 실행 (:8080)
make dev-web      # 터미널 2: Vite 개발 서버 (:5173, /api 는 :8080 으로 전달)
```

http://localhost:5173 을 엽니다.

실제와 같은 방식(데몬이 빌드된 웹 화면을 직접 제공):

```bash
make run          # http://localhost:8080
```

이 PC 의 실제 디스크로 보기(읽기 전용, 아무것도 쓰지 않음):

```bash
make run-host     # storage.backend: host, 실제 CPU·메모리 수치
```

모든 디스크가 "미할당"으로 나오고, OS 가 있는 디스크는 시스템 디스크로 표시됩니다. SMART 상태를
보려면 `smartctl`(`smartmontools` 패키지)이 있어야 하고 보통 root 권한이 필요합니다. 없으면 상태를
알 수 없다고 나옵니다. 여기서 앱과 VM 은 예시 데이터이고, 네트워크 정보는 실제 값입니다.

## 검사와 시험

```bash
make test         # go vet, go test, svelte-check, vitest
```

CI 는 푸시와 풀 리퀘스트마다 같은 검사를 합니다. 매주 한 번은 OS 이미지를 두 번 빌드해 결과가 같은지도
비교합니다.

전체 시험에는 시험용 VM 이 필요하고, **VM 의 시험용 디스크를 지웁니다.**

```bash
make image-dev usb-img vhdx            # VM 용 개발 이미지
make test-vm TESTS="shares auth"       # 일부만. TESTS 를 빼면 전부
```

개발용 이미지에는 콘솔 로그인이 들어 있습니다. 실제 PC 에는 절대 설치하지 마세요. 실제 PC 용 이미지는
`make release-img` 로 만듭니다.

## 예시(mock) 저장 방식

`internal/storage/mock` 은 8TB 패리티 디스크 1개, 데이터 디스크 3개(8/4/6TB, 하나는 SMART 경고, 하나는
잠든 상태), NVMe 캐시를 흉내 냅니다. 실제 디스크 없이도 웹 화면과 API 를 모두 만들 수 있습니다.
실제 SnapRAID 방식도 같은 `storage.Backend` 인터페이스를 구현하며 VM 에서 시험합니다. NonRAID 는
예정입니다.

## API 추가하기

1. 데이터를 알맞은 패키지(`internal/apps`, `internal/shares` 등)에 추가합니다.
2. `internal/api/` 에 경로를 등록하고 시험을 추가합니다.
3. 응답 형식을 `web/src/lib/api.ts` 에 똑같이 적습니다.
4. 화면에서 호출합니다. 여러 곳에서 실시간으로 보여 주는 데이터는 `web/src/lib/live.svelte.ts` 를
   거치면 한 번만 조회해 함께 씁니다.

## 약속

- 커밋 메시지와 코드 주석은 영어로 씁니다. 문서는 한국어가 기본이고 영어판은 따로 둡니다. 이슈는 두
  언어 모두 괜찮습니다.
- Go 는 `gofmt`, TS/Svelte 는 탭 들여쓰기를 씁니다(`.editorconfig` 참고).
- `web/src/lib` 에서 가져올 때는 `#lib/...` 별칭을 `.ts` 확장자까지 **붙여서** 씁니다
  (예: `#lib/api.ts`). SvelteKit 3 의 TypeScript 설정에 필요합니다.
