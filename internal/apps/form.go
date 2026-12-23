package apps

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Form is one service of a compose file the web form can show, with nothing
// the form does not know. It mirrors SimpleApp in web/src/lib/compose.ts.
type Form struct {
	Name       string   `json:"name" yaml:"-"`
	DependsOn  []string `json:"dependsOn" yaml:"depends_on"`
	Image      string   `json:"image" yaml:"image"`
	Env        []string `json:"env" yaml:"environment"`
	Ports      []string `json:"ports" yaml:"ports"`
	Volumes    []string `json:"volumes" yaml:"volumes"`
	Devices    []string `json:"devices" yaml:"devices"`
	CapAdd     []string `json:"capAdd" yaml:"cap_add"`
	Security   []string `json:"security" yaml:"security_opt"`
	Network    string   `json:"network" yaml:"network_mode"`
	ShmSize    string   `json:"shmSize" yaml:"shm_size"`
	Hostname   string   `json:"hostname" yaml:"hostname"`
	Privileged bool     `json:"privileged" yaml:"privileged"`
	Restart    string   `json:"-" yaml:"restart"`
	// It runs as the shared account, nobody:users (account.go).
	SharedAccount bool     `json:"sharedAccount" yaml:"-"`
	User          string   `json:"-" yaml:"user"`
	GroupAdd      []string `json:"-" yaml:"group_add"`
	// Limits: the CPUs it may use (cpuset "0-3"), and memory ("2g").
	Cpuset   string `json:"cpuset" yaml:"cpuset"`
	MemLimit string `json:"memLimit" yaml:"mem_limit"`
	// The app's own one only: x-openraid webui, after and delay.
	WebUI     string   `json:"webui" yaml:"-"`
	After     []string `json:"after" yaml:"-"`
	Delay     int      `json:"delay" yaml:"-"`
	HostPorts []string `json:"hostPorts" yaml:"-"` // x-openraid.ports
	HTTPS     bool     `json:"https" yaml:"-"`     // x-openraid.https
	Networks  any      `json:"-" yaml:"networks"`
	// The networks besides its own: an address of its own on the home
	// network (the LAN network, LanIP), and the network where apps find
	// each other by name.
	LAN    bool   `json:"lan" yaml:"-"`
	LANIP  string `json:"lanIp" yaml:"-"`
	Shared bool   `json:"shared" yaml:"-"`
}

// readNetworks fills LAN, LANIP and Shared, or says why the form cannot
// show the service's networks.
func (s *Form) readNetworks() string {
	svc := service{Networks: s.Networks}
	nets := svc.networkNames()
	if s.Networks != nil && len(nets) == 0 {
		return s.Name + ": networks 를 읽을 수 없습니다"
	}
	for n, ip := range nets {
		switch n {
		case "default":
		case SharedNetwork:
			s.Shared = true
		case LANNetwork:
			s.LAN, s.LANIP = true, ip
		default:
			return "UI 설정에는 " + n + " 네트워크가 없습니다"
		}
		if n != LANNetwork && ip != "" {
			return "UI 설정에는 " + n + " 네트워크의 고정 주소가 없습니다"
		}
	}
	if m, ok := s.Networks.(map[string]any); ok {
		for n, v := range m {
			if o, ok := v.(map[string]any); v != nil && (!ok || len(o) > 1 || len(o) == 1 && (n != LANNetwork || o["ipv4_address"] == nil)) {
				return "UI 설정에는 " + n + " 네트워크의 그 설정이 없습니다"
			}
		}
	}
	return ""
}

var unknownField = regexp.MustCompile(`field (\S+) not found`)

// ReadForm reads a compose file the form can show: its services in the
// file's order, the app's own one first. Anything else is refused with the
// reason and stays a compose file, so that nothing in it gets lost. name is
// the service an installed app must have; "" takes the first one.
func ReadForm(name, text string) ([]Form, error) {
	refuse := func(why string) ([]Form, error) { return nil, &RefusedError{Reason: why} }
	var f struct {
		Services map[string]Form `yaml:"services"`
		Networks map[string]struct {
			External bool `yaml:"external"`
		} `yaml:"networks"`
		Ext    formExt `yaml:"x-openraid"`
		Legacy formExt `yaml:"x-freeraid"` // apps made before the rename
	}
	d := yaml.NewDecoder(strings.NewReader(text))
	d.KnownFields(true)
	if err := d.Decode(&f); err != nil {
		if m := unknownField.FindStringSubmatch(err.Error()); m != nil {
			return refuse("UI 설정에는 " + m[1] + " 항목이 없습니다. 그 항목을 지우거나 compose 로 계속 편집하세요")
		}
		return refuse("compose 파일을 UI 설정으로 읽을 수 없습니다: " + firstLine(err.Error()))
	}
	if f.Ext.empty() {
		f.Ext = f.Legacy
	}
	for n, v := range f.Networks {
		if (n != SharedNetwork && n != LANNetwork) || !v.External {
			return refuse("UI 설정에는 " + n + " 네트워크 정의가 없습니다")
		}
	}
	order := serviceOrder(text)
	if len(f.Services) == 0 || len(order) != len(f.Services) {
		return refuse("services 가 없습니다")
	}
	if name == "" {
		name = order[0]
	}
	if _, ok := f.Services[name]; !ok {
		return refuse("앱 이름(" + name + ")과 같은 이름의 컨테이너가 없어 UI 설정으로 바꿀 수 없습니다")
	}
	order = append([]string{name}, slices.DeleteFunc(order, func(n string) bool { return n == name })...)
	var out []Form
	for _, n := range order {
		s := f.Services[n]
		s.Name = n
		other, through := strings.CutPrefix(s.Network, "service:")
		switch {
		case s.Image == "":
			return refuse(n + ": image 항목이 없습니다")
		case s.Restart != "unless-stopped":
			return refuse("UI 설정은 restart: unless-stopped 인 컨테이너만 보여줍니다 (" + n + ")")
		case through && (other == n || f.Services[other].Image == ""):
			return refuse(n + ": network_mode 의 " + other + " 컨테이너가 없습니다")
		case through && len(s.Ports) > 0:
			return refuse(n + ": 다른 컨테이너를 거치는 컨테이너는 포트를 직접 열 수 없습니다. 포트는 " + other + " 에 적으세요")
		case !through && s.Network != "" && s.Network != "host" && !strings.HasPrefix(s.Network, "container:"):
			return refuse("UI 설정에는 network_mode: " + s.Network + " 가 없습니다")
		}
		s.SharedAccount = sharedAccount(s.User)
		if s.User != "" && !s.SharedAccount {
			return refuse("UI 설정에는 user: " + s.User + " 가 없습니다 (공유 계정 nobody:users 만)")
		}
		for _, g := range s.GroupAdd {
			// The form adds the graphics card's group by itself.
			if !s.SharedAccount || !usesGPU(s.Devices) || g != "${RENDER_GID}" && g != strconv.Itoa(renderGID()) {
				return refuse("UI 설정에는 group_add 항목이 없습니다. 그 항목을 지우거나 compose 로 계속 편집하세요")
			}
		}
		if why := s.readNetworks(); why != "" {
			return refuse(why)
		}
		if s.LAN && f.Ext.Ports != nil {
			s.HostPorts, f.Ext.Ports = f.Ext.Ports, nil // the ports it listens on at its address
		}
		for _, d := range s.DependsOn {
			if _, ok := f.Services[d]; !ok || d == n {
				return refuse(n + ": depends_on 의 " + d + " 컨테이너가 없습니다")
			}
		}
		if (s.Network == "host" || strings.HasPrefix(s.Network, "container:")) && f.Ext.Ports != nil {
			s.HostPorts, f.Ext.Ports = f.Ext.Ports, nil // declared for this one
		}
		out = append(out, s)
	}
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			return refuse("UI 설정으로 바꾸면 # 설명 줄이 사라집니다. 그 줄을 지우거나 compose 로 계속 편집하세요")
		}
	}
	out[0].HTTPS = f.Ext.HTTPS
	out[0].WebUI, out[0].After, out[0].Delay = f.Ext.WebUI, f.Ext.After, f.Ext.Delay
	return out, nil
}

func usesGPU(devices []string) bool {
	return slices.ContainsFunc(devices, func(d string) bool { return strings.HasPrefix(d, "/dev/dri") })
}

// serviceOrder lists the services as the file has them (a Go map has no order).
func serviceOrder(text string) (names []string) {
	var doc yaml.Node
	if yaml.Unmarshal([]byte(text), &doc) != nil || len(doc.Content) == 0 {
		return nil
	}
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value == "services" {
			s := top.Content[i+1]
			for j := 0; j+1 < len(s.Content); j += 2 {
				names = append(names, s.Content[j].Value)
			}
		}
	}
	return names
}

// formExt is the x-openraid section as the form reads it.
type formExt struct {
	Ports []string `yaml:"ports"`
	HTTPS bool     `yaml:"https"`
	WebUI string   `yaml:"webui"`
	After []string `yaml:"after"`
	Delay int      `yaml:"delay"`
}

func (e formExt) empty() bool {
	return len(e.Ports) == 0 && !e.HTTPS && e.WebUI == "" && len(e.After) == 0 && e.Delay == 0
}
