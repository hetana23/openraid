package apps

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/openraid/openraid/internal/config"
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ValidName: a Compose project name, also used as folder names.
func ValidName(n string) error {
	if !nameRE.MatchString(n) {
		return fmt.Errorf("앱 이름은 영문 소문자·숫자·-·_ 로 1~63자, 첫 글자는 영문자나 숫자여야 합니다")
	}
	if slices.Contains(reservedNames, n) {
		return fmt.Errorf("%q 는 쓸 수 없는 이름입니다 (화면 주소와 겹침)", n)
	}
	return nil
}

// reservedNames are API paths under /apps/.
var reservedNames = []string{"settings", "check", "check-updates", "backup"}

// Report is the result of checking a compose file.
type Report struct {
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
	Services []string `json:"services"`
	Ports    []int    `json:"ports"` // published host ports
	// Ports a host-network service listens on, from x-openraid.ports: a
	// container in the host's network publishes nothing, so the firewall
	// cannot know them otherwise.
	HostTCP []int `json:"hostTCP,omitempty"`
	HostUDP []int `json:"hostUDP,omitempty"`
	Web     int   `json:"-"` // the first TCP port in the file
	HTTPS   bool  `json:"-"`
	// Containers of other apps this one shares the network of
	// (network_mode: "container:<name>", such as a VPN), and the ports it
	// listens on there (x-openraid.ports): that app publishes them.
	Joins  []string `json:"joins,omitempty"`
	Inside []int    `json:"-"`
	// x-openraid.webui, after and delay.
	WebUI string   `json:"-"`
	After []string `json:"-"`
	Delay int      `json:"-"`
	// The LAN network (an address of its own on the home network): the
	// fixed addresses asked for.
	UsesLAN bool     `json:"-"`
	LAN     []string `json:"-"`
}

// Host folders an app may use without a warning: the shares, the cache
// (appdata) and the array disks. Relative paths go to the app's appdata.
var safeRoots = []string{"/mnt/user/", "/mnt/cache/", "/mnt/disk"}

// drivesVolume is how an app gets the cloud drives: the folder above them,
// with "rslave", or it keeps a dead folder when a drive is attached again.
const drivesVolume = config.DrivesRoot + ":/drives:ro,rslave"

type service struct {
	Image         string   `yaml:"image"`
	ContainerName string   `yaml:"container_name"`
	Build         any      `yaml:"build"`
	Privileged    bool     `yaml:"privileged"`
	NetworkMode   string   `yaml:"network_mode"`
	Pid           string   `yaml:"pid"`
	CapAdd        []string `yaml:"cap_add"`
	Devices       []any    `yaml:"devices"`
	Ports         []any    `yaml:"ports"`
	Volumes       []any    `yaml:"volumes"`
	User          string   `yaml:"user"`
	Environment   any      `yaml:"environment"` // a list or a map
	Networks      any      `yaml:"networks"`    // a list of names, or name: {ipv4_address}
}

// networkNames reads a service's networks: names, and the fixed IPv4
// address asked for on each ("" if none).
func (s service) networkNames() map[string]string {
	out := map[string]string{}
	switch x := s.Networks.(type) {
	case []any:
		for _, n := range x {
			out[fmt.Sprint(n)] = ""
		}
	case map[string]any:
		for n, v := range x {
			ip := ""
			if m, ok := v.(map[string]any); ok {
				ip, _ = m["ipv4_address"].(string)
			}
			out[n] = ip
		}
	}
	return out
}

type composeFile struct {
	Services map[string]service `yaml:"services"`
	// Compose ignores x- keys; this one is OpenRAID's. Apps made before the
	// rename have x-freeraid (Legacy), read the same way.
	Ext    composeExt `yaml:"x-openraid"`
	Legacy composeExt `yaml:"x-freeraid"`
}

// composeExt is the x-openraid section of a compose file.
type composeExt struct {
	Ports []any `yaml:"ports"` // 8123 or "1900/udp"
	HTTPS bool  `yaml:"https"` // the web page speaks HTTPS
	// WebUI is the web page's address, as in Unraid's templates:
	// http://[IP]:[PORT:8080]/admin (the port inside the container).
	WebUI string `yaml:"webui"`
	// After are apps to start first; Delay the seconds to wait after
	// starting this one before the next (Unraid's start order).
	After []string `yaml:"after"`
	Delay int      `yaml:"delay"`
}

func (e composeExt) empty() bool {
	return len(e.Ports) == 0 && !e.HTTPS && e.WebUI == "" && len(e.After) == 0 && e.Delay == 0
}

// ext is the app's x-openraid section, or x-freeraid from before the rename.
func (f *composeFile) ext() *composeExt {
	if f.Ext.empty() && !f.Legacy.empty() {
		return &f.Legacy
	}
	return &f.Ext
}

var webUIRE = regexp.MustCompile(`^(https?)://\[IP\](?::\[PORT:(\d{1,5})\]|:(\d{1,5}))?(/[^\s]*)?$`)

// webUI reads x-openraid.webui: the scheme, the port inside the container
// (0: the usual web port) and the path.
func webUI(s string) (tls bool, port int, path string, ok bool) {
	m := webUIRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return false, 0, "", false
	}
	p := m[2]
	if p == "" {
		p = m[3]
	}
	port, _ = strconv.Atoi(p)
	return m[1] == "https", port, m[4], port <= 65535
}

// hostPorts reads x-openraid.ports.
func (f composeFile) hostPorts() (tcp, udp []int, err error) {
	for _, v := range f.ext().Ports {
		num, proto, _ := strings.Cut(fmt.Sprint(v), "/")
		n, cerr := strconv.Atoi(num)
		if cerr != nil || n < 1 || n > 65535 || (proto != "" && proto != "tcp" && proto != "udp") {
			return nil, nil, fmt.Errorf("x-openraid.ports: %v 는 포트가 아닙니다 (예: 8123, \"1900/udp\")", v)
		}
		if proto == "udp" {
			udp = append(udp, n)
		} else {
			tcp = append(tcp, n)
		}
	}
	return tcp, udp, nil
}

// analyze reads a compose file for the things OpenRAID checks itself:
// published ports (conflicts) and settings that reach outside the
// container (warnings). Compose validates the rest (config -q).
func analyze(text string) Report {
	r := Report{Errors: []string{}, Warnings: []string{}, Services: []string{}, Ports: []int{}}
	var f composeFile
	if err := yaml.Unmarshal([]byte(text), &f); err != nil {
		r.Errors = append(r.Errors, "YAML 문법 오류: "+firstLine(err.Error()))
		return r
	}
	if len(f.Services) == 0 {
		r.Errors = append(r.Errors, "services 가 없습니다")
		return r
	}
	for name := range f.Services {
		r.Services = append(r.Services, name)
	}
	sort.Strings(r.Services)
	x := f.ext()
	r.HTTPS = x.HTTPS
	r.WebUI, r.After, r.Delay = x.WebUI, x.After, x.Delay
	if _, _, _, ok := webUI(r.WebUI); r.WebUI != "" && !ok {
		r.Errors = append(r.Errors, fmt.Sprintf("x-openraid.webui %q: http://[IP]:[PORT:8080]/경로 처럼 적으세요", r.WebUI))
	}
	if r.Delay < 0 || r.Delay > 600 {
		r.Errors = append(r.Errors, "x-openraid.delay 는 0~600 초입니다")
	}
	seen := map[int]string{}
	host := false
	// File order, so "the first port in the file" (the web page) is really
	// the first one written, not the first service by name.
	for _, name := range inFileOrder(text, r.Services) {
		s := f.Services[name]
		if s.Image == "" && s.Build == nil {
			r.Errors = append(r.Errors, fmt.Sprintf("%s: image 가 없습니다", name))
		}
		if s.Build != nil {
			r.Errors = append(r.Errors, fmt.Sprintf("%s: build 는 지원하지 않습니다 — 만들어진 이미지(image)를 쓰세요", name))
		}
		if s.Privileged {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: privileged — 컨테이너가 서버 전체를 제어할 수 있습니다", name))
		}
		nets := s.networkNames()
		if ip, ok := nets[LANNetwork]; ok {
			r.UsesLAN = true
			if ip != "" {
				r.LAN = append(r.LAN, ip)
			}
			if len(nets) == 1 && len(s.Ports) > 0 {
				r.Errors = append(r.Errors, fmt.Sprintf("%s: LAN 에 직접 연결하면 포트 연결(ports)은 쓰이지 않습니다 — 앱의 주소로 바로 접속합니다", name))
			}
		}
		if other, ok := strings.CutPrefix(s.NetworkMode, "container:"); ok {
			if len(s.Ports) > 0 {
				r.Errors = append(r.Errors, fmt.Sprintf("%s: 다른 컨테이너(%s)의 네트워크를 쓰면 포트를 열 수 없습니다 — 포트는 %s 쪽에 여세요", name, other, other))
			}
			if other == "" {
				r.Errors = append(r.Errors, fmt.Sprintf("%s: network_mode: container: 뒤에 컨테이너 이름이 없습니다", name))
			} else if !slices.Contains(r.Joins, other) {
				r.Joins = append(r.Joins, other)
			}
		}
		if s.NetworkMode == "host" {
			host = true
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: NAS 의 네트워크를 그대로 씁니다 (network_mode: host)", name))
		}
		if s.Pid == "host" {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: pid: host — 서버의 모든 프로세스가 보입니다", name))
		}
		for _, c := range s.CapAdd {
			if c == "ALL" || c == "SYS_ADMIN" {
				r.Warnings = append(r.Warnings, fmt.Sprintf("%s: cap_add %s — 서버를 제어할 수 있는 권한입니다", name, c))
			}
		}
		if s.writesShares() && s.asRoot() {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: root 로 공유 폴더에 씁니다 — 앱이 만든 파일을 Windows 에서 지우거나 고치지 못할 수 있습니다. \"공유 계정으로 실행\"을 켜세요 (compose: user: \"${PUID}:${PGID}\")", name))
		}
		if len(s.Devices) > 0 {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: 장치(devices)를 직접 씁니다", name))
		}
		for _, v := range s.Volumes {
			src := volumeSource(v)
			switch {
			case src == "" || !strings.HasPrefix(src, "/") && !strings.HasPrefix(src, "~"):
				// named volume or a path relative to the app's appdata
			case src == "/var/run/docker.sock" || src == "/run/docker.sock":
				r.Warnings = append(r.Warnings, fmt.Sprintf("%s: Docker 소켓 연결 — 컨테이너가 다른 컨테이너와 서버를 제어할 수 있습니다", name))
			case src == config.DrivesRoot || strings.HasPrefix(src, config.DrivesRoot+"/"):
				if filepath.Clean(src) != config.DrivesRoot || !followsMounts(v) {
					r.Warnings = append(r.Warnings, fmt.Sprintf("%s: 외부 드라이브 연결 — 드라이브가 끊겼다 다시 연결되면 앱에서는 안 보일 수 있습니다. 볼륨을 %s 로 쓰세요", name, drivesVolume))
				}
			case !underSafeRoot(src):
				r.Warnings = append(r.Warnings, fmt.Sprintf("%s: 서버 폴더 %s 연결 — 공유(/mnt/user)나 appdata 밖입니다", name, src))
			}
		}
		for _, p := range s.Ports {
			for _, hp := range publishedPorts(p) {
				if r.Web == 0 && !strings.HasSuffix(fmt.Sprint(p), "/udp") {
					r.Web = hp
				}
				if other, dup := seen[hp]; dup && other != name {
					r.Errors = append(r.Errors, fmt.Sprintf("포트 %d를 %s와 %s가 같이 씁니다", hp, other, name))
					continue
				}
				if _, dup := seen[hp]; !dup {
					seen[hp] = name
					r.Ports = append(r.Ports, hp)
				}
			}
		}
	}
	if !host && (len(r.Joins) > 0 || r.UsesLAN) {
		// The ports are the other container's: nothing to open here.
		tcp, _, err := f.hostPorts()
		if err != nil {
			r.Errors = append(r.Errors, err.Error())
		}
		r.Inside = tcp
	}
	if host {
		tcp, udp, err := f.hostPorts()
		switch {
		case err != nil:
			r.Errors = append(r.Errors, err.Error())
		case len(tcp)+len(udp) == 0:
			r.Warnings = append(r.Warnings, "host 네트워크 앱의 포트를 알 수 없어 방화벽이 막습니다 — 파일 끝에 x-openraid: { ports: [8123] } 처럼 적으면 LAN 에 열립니다")
		}
		r.HostTCP, r.HostUDP = tcp, udp
		if r.Web == 0 && len(tcp) > 0 {
			r.Web = tcp[0]
		}
		for _, p := range tcp {
			if !slices.Contains(r.Ports, p) {
				r.Ports = append(r.Ports, p) // conflicts are checked like published ones
			}
		}
	}
	sort.Ints(r.Ports)
	return r
}

func firstLine(s string) string { return strings.SplitN(s, "\n", 2)[0] }

func underSafeRoot(p string) bool {
	for _, r := range safeRoots {
		if strings.HasPrefix(p, r) {
			return true
		}
	}
	return false
}

// volumeSource is a volume's host side: "src:dst[:mode]" or the long form.
func volumeSource(v any) string {
	switch x := v.(type) {
	case string:
		if i := strings.Index(x, ":"); i > 0 {
			return x[:i]
		}
		return "" // anonymous volume
	case map[string]any:
		if t, _ := x["type"].(string); t != "" && t != "bind" {
			return ""
		}
		s, _ := x["source"].(string)
		return s
	}
	return ""
}

// followsMounts: the volume sees what is mounted under it later.
func followsMounts(v any) bool {
	slave := func(s string) bool { return s == "rslave" || s == "rshared" }
	switch x := v.(type) {
	case string:
		p := strings.Split(x, ":")
		return len(p) > 2 && slices.ContainsFunc(strings.Split(p[len(p)-1], ","), slave)
	case map[string]any:
		b, _ := x["bind"].(map[string]any)
		s, _ := b["propagation"].(string)
		return slave(s)
	}
	return false
}

// publishedPorts reads the host ports of one ports entry: "8080:80",
// "127.0.0.1:8080:80/tcp", "8000-8002:8000-8002", "80" (not published),
// or the long form {published: 8080, target: 80}.
func publishedPorts(v any) []int {
	switch x := v.(type) {
	case int:
		return nil // container port only
	case string:
		x = strings.SplitN(x, "/", 2)[0]
		parts := strings.Split(x, ":")
		if len(parts) < 2 {
			return nil
		}
		return portRange(parts[len(parts)-2])
	case map[string]any:
		switch p := x["published"].(type) {
		case int:
			return []int{p}
		case string:
			return portRange(p)
		}
	}
	return nil
}

func portRange(s string) []int {
	lo, hi, isRange := strings.Cut(s, "-")
	a, err := strconv.Atoi(lo)
	if err != nil {
		return nil // e.g. "${PORT}": compose's check catches what is wrong
	}
	if !isRange {
		return []int{a}
	}
	b, err := strconv.Atoi(hi)
	if err != nil || b < a || b-a > 1000 {
		return []int{a}
	}
	out := make([]int, 0, b-a+1)
	for p := a; p <= b; p++ {
		out = append(out, p)
	}
	return out
}

// firstImage is the first service's image, for apps not created yet.
func firstImage(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var f composeFile
	if yaml.Unmarshal(data, &f) != nil {
		return ""
	}
	names := make([]string, 0, len(f.Services))
	for n := range f.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if f.Services[n].Image != "" {
			return f.Services[n].Image
		}
	}
	return ""
}

// inFileOrder puts the sorted service names in file order; names the file
// does not place keep their sorted order at the end.
func inFileOrder(text string, sorted []string) []string {
	var out []string
	for _, n := range append(serviceOrder(text), sorted...) {
		if slices.Contains(sorted, n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
