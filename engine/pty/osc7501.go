package pty

import (
	"encoding/base64"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// OSC7501CapabilityReply 是终端收到 `ESC ] 7501 ; ? ST` 探测时向程序回写的能力声明。
const OSC7501CapabilityReply = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth\x1b\\"

const (
	maxOSC7501RawLen       = 4087 // ESC ] 7501 ; (7) + body + ST (2) <= 4096
	maxOSC7501IDLen        = 128
	maxOSC7501IDSegments   = 8
	maxOSC7501SegmentLen   = 32
	maxOSC7501AppLen       = 32
	maxOSC7501TitleEncoded = 256
	maxOSC7501TitleDecoded = 192
	maxOSC7501MsgEncoded   = 2732
	maxOSC7501MsgDecoded   = 2048
	maxOSC7501SubTasks     = 64
)

// ProgramStatus 表示程序通过 OSC 7501（Program Status Protocol）主动上报的语义状态。
type ProgramStatus struct {
	ID        string    `json:"id,omitempty"`
	State     string    `json:"state"`
	Kind      string    `json:"kind,omitempty"`
	Progress  *int      `json:"progress,omitempty"`
	App       string    `json:"app,omitempty"`
	Title     string    `json:"title,omitempty"`
	Message   string    `json:"message,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`

	// Replayed 表示这是 SSH 重连后重放的状态，而且断线前就见过，不用再通知一次。
	Replayed bool `json:"-"`
	replay   bool
}

// sameReport 判断两次上报的内容是不是一样，不看时间。
func (p ProgramStatus) sameReport(o ProgramStatus) bool {
	return p.State == o.State && p.Kind == o.Kind && p.App == o.App && p.Title == o.Title && p.Message == o.Message
}

func (p ProgramStatus) clone() ProgramStatus {
	cp := p
	if p.Progress != nil {
		v := *p.Progress
		cp.Progress = &v
	}
	return cp
}

func isValidOSC7501Token(s string, maxLen int) bool {
	if len(s) == 0 || len(s) > maxLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '+' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func isValidOSC7501ID(id string) bool {
	if len(id) == 0 || len(id) > maxOSC7501IDLen {
		return false
	}
	parts := strings.Split(id, "/")
	if len(parts) == 0 || len(parts) > maxOSC7501IDSegments {
		return false
	}
	for _, seg := range parts {
		if !isValidOSC7501Token(seg, maxOSC7501SegmentLen) {
			return false
		}
	}
	return true
}

func decodeOSC7501Base64(enc string, maxEncoded, maxDecoded int) (string, bool) {
	if len(enc) == 0 {
		return "", true
	}
	if len(enc) > maxEncoded {
		return "", false
	}
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(enc)
		if err != nil {
			return "", false
		}
	}
	if len(b) > maxDecoded || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

func parseOSC7501(raw string, now time.Time) (status ProgramStatus, isClear bool, isQuery bool, ok bool) {
	if raw == "?" {
		return ProgramStatus{}, false, true, true
	}
	if raw == "" || len(raw) > maxOSC7501RawLen {
		return ProgramStatus{}, false, false, false
	}

	var (
		stateVal string
		hasState bool
		kindVal  string
		hasKind  bool
		progress int
		hasProg  bool
		idVal    string
		appVal   string
		titleVal string
		msgVal   string
		replay   bool
	)

	for _, part := range strings.Split(raw, ":") {
		k, v, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		switch k {
		case "state":
			switch v {
			case "idle", "working", "done", "blocked", "error", "clear":
				stateVal = v
				hasState = true
			default:
				return ProgramStatus{}, false, false, false
			}
		case "id":
			if !isValidOSC7501ID(v) {
				return ProgramStatus{}, false, false, false
			}
			idVal = v
		case "kind":
			switch v {
			case "permission", "question", "auth":
				kindVal = v
				hasKind = true
			default:
				return ProgramStatus{}, false, false, false
			}
		case "progress":
			if v == "" {
				return ProgramStatus{}, false, false, false
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 100 {
				return ProgramStatus{}, false, false, false
			}
			progress = n
			hasProg = true
		case "replay":
			replay = v == "1"
		case "app":
			if !isValidOSC7501Token(v, maxOSC7501AppLen) {
				return ProgramStatus{}, false, false, false
			}
			appVal = v
		case "title":
			dec, valid := decodeOSC7501Base64(v, maxOSC7501TitleEncoded, maxOSC7501TitleDecoded)
			if !valid {
				return ProgramStatus{}, false, false, false
			}
			titleVal = dec
		case "msg":
			dec, valid := decodeOSC7501Base64(v, maxOSC7501MsgEncoded, maxOSC7501MsgDecoded)
			if !valid {
				return ProgramStatus{}, false, false, false
			}
			msgVal = dec
		}
	}

	if !hasState {
		return ProgramStatus{}, false, false, false
	}
	if stateVal == "clear" {
		return ProgramStatus{ID: idVal, State: "clear", UpdatedAt: now}, true, false, true
	}

	out := ProgramStatus{
		ID:        idVal,
		State:     stateVal,
		App:       appVal,
		Title:     titleVal,
		Message:   msgVal,
		UpdatedAt: now,
		replay:    replay,
	}
	if hasKind && stateVal == "blocked" {
		out.Kind = kindVal
	}
	if hasProg && (stateVal == "working" || stateVal == "blocked") {
		pv := progress
		out.Progress = &pv
	}
	return out, false, false, true
}
