package snapraid

import (
	"regexp"
	"strconv"
	"strings"
)

// Status is what OpenRAID needs from `snapraid status`.
type Status struct {
	Files            int  // files known to SnapRAID
	SyncInProgress   bool // parity is incomplete: an interrupted sync must be resumed
	SyncProgressPct  int  // how far the interrupted sync got
	NeverScrubbedPct int  // share of the array never scrubbed (0 when fully scrubbed once)
	OldestScrubDays  int
	NewestScrubDays  int
	Errors           int // blocks with errors; > 0 means data needs `fix`
	RehashNeeded     bool
	// Warnings are SnapRAID's "WARNING!" messages other than the
	// not-fully-synced one (e.g. content files of different size).
	Warnings []string
	// Fresh: no content file exists yet (never synced, e.g. a new array).
	Fresh bool
	// DiskFiles is the file count per data disk from SnapRAID's own records.
	// It stays available while a disk is missing: it is what a rebuild of
	// that disk would bring back.
	DiskFiles map[string]int
	// DiskUsedGB is the space each data disk's files take, in GB (SnapRAID
	// rounds down): a replacement disk must hold at least this much.
	DiskUsedGB map[string]uint64
}

var (
	reScrubAge    = regexp.MustCompile(`oldest block was scrubbed (\d+) days ago, the median \d+, the newest (\d+)`)
	reNotScrubbed = regexp.MustCompile(`(\d+)% of the array is not scrubbed`)
	reErrors      = regexp.MustCompile(`(?i)there (?:are|is) (\d+) errors?`)
	reTotalRow    = regexp.MustCompile(`^\s*(\d+)\s+\d+\s+\d+\s+[-\d.]+\s+\d+\s+\d+\s+\d+%\s*$`)
	// Per-disk row of the status table: "       1       0       0    -4.4       0       3   3% disk3"
	reDiskRow = regexp.MustCompile(`^\s*(\d+)\s+\d+\s+\d+\s+[-\d.]+\s+(\d+)\s+\d+\s+\d+%\s+(\S+)\s*$`)
	// "You have a sync in progress at 79%." (captured after cancelling a sync)
	reSyncAt = regexp.MustCompile(`sync in progress at (\d+)%`)
)

// ParseStatus reads `snapraid status` output. Unknown lines are ignored so a
// newer SnapRAID with extra lines still parses; anything that looks like
// trouble but isn't understood is treated conservatively by the caller.
func ParseStatus(out string) Status {
	var s Status
	afterSeparator, inWarning := false, false
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		isWarning := strings.HasPrefix(t, "WARNING!")
		switch {
		case isWarning && strings.Contains(t, "NOT fully synced"):
			// Real wording: "WARNING! The array is NOT fully synced."
			s.SyncInProgress = true
			inWarning = false
			continue
		case isWarning:
			s.Warnings = append(s.Warnings, strings.TrimSpace(strings.TrimPrefix(t, "WARNING!")))
			inWarning = true
			continue
		case inWarning && t != "" && !strings.HasPrefix(t, "Using ") && !strings.HasPrefix(t, "SnapRAID status"):
			// Continuation line, e.g. "Likely one of the two is broken!"
			s.Warnings[len(s.Warnings)-1] += " " + t
			continue
		}
		inWarning = false
		switch {
		case strings.HasPrefix(t, "-----"):
			afterSeparator = true
		case afterSeparator && reTotalRow.MatchString(line):
			s.Files, _ = strconv.Atoi(reTotalRow.FindStringSubmatch(line)[1])
			afterSeparator = false
		case !afterSeparator && reDiskRow.MatchString(line):
			m := reDiskRow.FindStringSubmatch(line)
			if s.DiskFiles == nil {
				s.DiskFiles, s.DiskUsedGB = map[string]int{}, map[string]uint64{}
			}
			s.DiskFiles[m[3]], _ = strconv.Atoi(m[1])
			s.DiskUsedGB[m[3]], _ = strconv.ParseUint(m[2], 10, 64)
		case reScrubAge.MatchString(t):
			m := reScrubAge.FindStringSubmatch(t)
			s.OldestScrubDays, _ = strconv.Atoi(m[1])
			s.NewestScrubDays, _ = strconv.Atoi(m[2])
		case reNotScrubbed.MatchString(t):
			s.NeverScrubbedPct, _ = strconv.Atoi(reNotScrubbed.FindStringSubmatch(t)[1])
		case reSyncAt.MatchString(t):
			s.SyncInProgress = true
			s.SyncProgressPct, _ = strconv.Atoi(reSyncAt.FindStringSubmatch(t)[1])
		case strings.Contains(t, "rehash") && !strings.HasPrefix(t, "No rehash"):
			s.RehashNeeded = true
		case reErrors.MatchString(t):
			s.Errors, _ = strconv.Atoi(reErrors.FindStringSubmatch(t)[1])
		}
	}
	s.Warnings, s.Fresh = cleanWarnings(s.Warnings, out)
	return s
}

// noContent is printed when no copy of the content file exists — the
// normal state of an array that has never been synced.
const noContent = "No content file found. Assuming empty."

// contentDiffers replaces SnapRAID's "Content files '…' and '…' have a
// different size! Likely one of the two is broken!".
const contentDiffers = "SnapRAID 기록 파일(content)이 서로 다릅니다. 동기화 중에 전원이 꺼지면 생깁니다. 바뀌거나 지워진 파일 수가 예상과 맞으면 강제 동기화로 다시 맞추세요"

// cleanWarnings drops SnapRAID warnings that are expected rather than
// alarming (captured on a freshly created array in the VM):
//   - "Free space info will be valid after the first sync." — always informational;
//   - "Content file ... not found, attempting with another copy..." — expected
//     when *no* copy exists yet (followed by noContent). If only some copies
//     are missing, the warning stays: that is a real problem.
func cleanWarnings(ws []string, out string) ([]string, bool) {
	fresh := strings.Contains(out, noContent)
	var kept []string
	for _, w := range ws {
		switch {
		case strings.HasPrefix(w, "Free space info will be valid after the first sync"):
		// After a disk replacement (seen in the VM): "UUID is changed for
		// disks: 'disk2'. Inodes are not used to detect move operations."
		// Informational only; it would otherwise block the sync that follows
		// every rebuild. A swapped disk with vanished files still raises
		// SnapRAID's "all the files ... are now missing" warning.
		case strings.HasPrefix(w, "UUID is changed for disks"):
		case fresh && strings.HasPrefix(w, "Content file") && strings.Contains(w, "not found"):
		// The power went out while a sync saved its records (seen in the VM).
		// The next sync writes them all again. What follows in the output
		// ("Comparing...", the changed files) is not part of the warning.
		case strings.HasPrefix(w, "Content files") && strings.Contains(w, "different size"):
			kept = append(kept, contentDiffers)
		default:
			kept = append(kept, w)
		}
	}
	return kept, fresh
}

// Changes is what changed since the last sync (`snapraid diff`).
type Changes struct {
	Equal, Added, Removed, Updated, Moved, Copied, Restored int
	// Warnings are SnapRAID's own alarms, e.g. all files of a disk missing —
	// the situation where a blind sync would destroy the ability to recover.
	Warnings []string
	Fresh    bool // never synced: no content file yet
}

// Pending reports whether anything is unprotected until the next sync.
func (c Changes) Pending() int {
	return c.Added + c.Removed + c.Updated + c.Moved + c.Copied + c.Restored
}

var reCount = regexp.MustCompile(`^\s*(\d+)\s+(equal|added|removed|updated|moved|copied|restored)\s*$`)

// ParseDiff reads `snapraid diff` output (exit status 2 means "differences").
func ParseDiff(out string) Changes {
	var c Changes
	var warn []string
	inWarning := false
	for _, line := range strings.Split(out, "\n") {
		if m := reCount.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[1])
			switch m[2] {
			case "equal":
				c.Equal = n
			case "added":
				c.Added = n
			case "removed":
				c.Removed = n
			case "updated":
				c.Updated = n
			case "moved":
				c.Moved = n
			case "copied":
				c.Copied = n
			case "restored":
				c.Restored = n
			}
			inWarning = false
			continue
		}
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "WARNING!"):
			inWarning = true
			warn = append(warn, strings.TrimSpace(strings.TrimPrefix(t, "WARNING!")))
		case inWarning && t != "":
			warn[len(warn)-1] += " " + t
		}
	}
	c.Warnings, c.Fresh = cleanWarnings(warn, out)
	return c
}

// Progress lines, e.g.
//
//	"37%, 1671 MB"                                  (captured in the VM)
//	"37%, 1671 MB, 120 MB/s, 3 stripe/s, CPU 5%, 0:12 ETA" (with speed, after warm-up)
//	"100% completed, 3545 MB accessed in 0:00"
var (
	reProgress = regexp.MustCompile(`^\s*(\d+)%, (\d+) MB(?:, (\d+) MB/s)?(?:, \d+ stripe/s)?(?:, CPU \d+%)?(?:, (\d+):(\d+) ETA)?\s*$`)
	reDone     = regexp.MustCompile(`^\s*100% completed, (\d+) MB accessed`)
)

// ProgressLine is one parsed progress update.
type ProgressLine struct {
	Percent   float64
	MB        uint64
	MBPerSec  uint64
	ETASecond int64
	HasETA    bool
}

// ParseProgress recognizes a SnapRAID progress line.
func ParseProgress(line string) (ProgressLine, bool) {
	if m := reDone.FindStringSubmatch(line); m != nil {
		mb, _ := strconv.ParseUint(m[1], 10, 64)
		return ProgressLine{Percent: 100, MB: mb}, true
	}
	m := reProgress.FindStringSubmatch(line)
	if m == nil {
		return ProgressLine{}, false
	}
	p := ProgressLine{}
	pct, _ := strconv.Atoi(m[1])
	p.Percent = float64(pct)
	p.MB, _ = strconv.ParseUint(m[2], 10, 64)
	if m[3] != "" {
		p.MBPerSec, _ = strconv.ParseUint(m[3], 10, 64)
	}
	if m[4] != "" {
		h, _ := strconv.ParseInt(m[4], 10, 64)
		mins, _ := strconv.ParseInt(m[5], 10, 64)
		p.ETASecond, p.HasETA = h*3600+mins*60, true
	}
	return p, true
}
