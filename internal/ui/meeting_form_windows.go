package ui

import (
	"cmp"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/store/sqlite"
)

const minutesMessage = "회의록 작성 후 메일 보내기"

func (p *page) openMeetingRule(title string) {
	p.meetingWatch.prefill = strings.Join(strings.Fields(title), " ")
	p.selectGroup(3)
}

func (p *page) meetingStatus() (string, tone) {
	m := &p.meetingWatch
	switch {
	case !m.rule.Enabled:
		return "꺼짐", toneNone
	case p.Isolated:
		return "테스트 환경", toneNone
	case !flowGateFor(p.settings, p.Isolated, p.Engine != nil, p.syncStatus.LoggedIn).online:
		return "연결 필요", toneWarn
	case m.failure != "":
		return "다시 시도 중", toneWarn
	case m.busy || m.last.IsZero():
		return "확인 중", toneInfo
	default:
		return "사용 중", toneSuccess
	}
}

func (p *page) flowReminderForm() func() {
	m := &p.meetingWatch
	delays := []int{0, 5, 10, 15, 30, 60}
	delayNames := []string{"종료 즉시"}
	for _, n := range delays[1:] {
		delayNames = append(delayNames, fmt.Sprintf("종료 %d분 후", n))
	}
	var enable, keyword, delay, message *control
	reset := func() {
		enable.setChecked(m.rule.Enabled)
		keyword.set(m.rule.Keyword)
		message.set(cmp.Or(m.rule.Message, minutesMessage))
		delay.choose(0)
		for i, n := range delays {
			if n == m.rule.DelayMinutes {
				delay.choose(i)
			}
		}
	}
	save := func() {
		rule := flow.MeetingRule{
			Enabled: enable.checked(), Keyword: keyword.value(), Message: message.value(),
			DelayMinutes: delays[max(0, delay.index())], Since: m.rule.Since,
		}
		if rule.Enabled && rule.Keyword == "" {
			p.reject(invalidField("keyword", "일정 제목에 들어가는 문구를 입력해 주세요."), map[string]*control{"keyword": keyword})
			return
		}
		if rule.Enabled && (rule.Message == "" || utf8.RuneCountInString(rule.Message) > 50) {
			p.reject(invalidField("message", "알림 문구는 1~50자로 입력해 주세요."), map[string]*control{"message": message})
			return
		}
		if rule.Enabled && (!m.rule.Enabled || rule.Keyword != m.rule.Keyword || rule.DelayMinutes != m.rule.DelayMinutes) {
			rule.Since = time.Now()
		}
		if err := p.store.SaveMeetingReminder(sqlite.MeetingReminder{Rule: rule, Sent: m.sent}); err != nil {
			p.warn(step("회의록 알림 설정을 저장하지 못했습니다.", err))
			return
		}
		m.rule, m.failure, m.next, m.last = rule, "", flow.MeetingAlert{}, time.Time{}
		p.main.InvalidateRect(nil, false)
		p.pollMeetings()
		p.success("이 PC에 회의록 알림 설정을 저장했습니다.")
	}

	p.with(anchorAuto, span{248, 758}, func() {
		p.card(248, 116, 510, 534)
		p.title(270, 138, 300, "회의 종료 후 알림")
		p.right(func() { enable = p.check(645, 136, 96, "알림 켜기", false) })
		p.line(270, 180, 466)
		p.label(270, 194, 466, "일정 제목에 포함된 문구")
		keyword = p.edit(270, 232, 466, fieldH, "").cue("예시  격주 운영 회의")
		p.caption(270, 274, 466, 42, "공통 문구만 입력하세요. 공백과 대소문자는 무시합니다.")
		p.label(270, 326, 466, "알림 시점")
		delay = p.combo(270, 364, 466, delayNames, 0)
		p.label(270, 416, 466, "알림 문구")
		message = p.edit(270, 454, 466, fieldH, "").cue(minutesMessage)
		p.caption(270, 496, 466, 28, "회의 제목과 종료 시각도 표시됩니다.")
		p.line(270, 568, 466)
		p.right(func() {
			p.ghost(506, 590, 94, "되돌리기", reset)
			b := p.button(608, 590, 128, "저장", true, save)
			submitWith(b, keyword, message)
		})
	})
	p.with(anchorAuto, span{774, 1136}, func() {
		p.card(774, 116, 362, 294)
		p.title(796, 138, 178, "다음 알림")
		p.right(func() {
			p.pillArt(976, 138, 138, true, func() string { s, _ := p.meetingStatus(); return s }, func() tone { _, t := p.meetingStatus(); return t })
		})
		p.dynamic(796, 194, 318, 32, fontSection, blue, 0, func() string {
			if m.failure != "" {
				return "일정 확인 대기"
			}
			if !m.rule.Enabled {
				return "설정 전"
			}
			if p.Isolated && m.next.ID == "" {
				return "테스트 환경"
			}
			if !p.Isolated && !flowGateFor(p.settings, p.Isolated, p.Engine != nil, p.syncStatus.LoggedIn).online {
				return "Flow 연결 대기"
			}
			if m.next.ID != "" {
				return m.next.DueAt.In(flowZone).Format("1월 2일  15:04")
			}
			if m.last.IsZero() {
				return "일정 확인 중"
			}
			return "3주 내 일치하는 일정 없음"
		})
		p.dynamic(796, 230, 318, 28, fontBody, ink, 0, func() string {
			if m.failure != "" {
				return m.failure
			}
			if !m.rule.Enabled {
				return "제목을 입력하고 알림을 켜 주세요."
			}
			if p.Isolated && m.next.ID == "" {
				return "실제 알림은 전송되지 않습니다."
			}
			if !p.Isolated && !flowGateFor(p.settings, p.Isolated, p.Engine != nil, p.syncStatus.LoggedIn).online {
				return "설정에서 Flow 연동을 확인해 주세요."
			}
			return m.next.Title
		})
		p.line(796, 280, 318)
		p.dynamic(796, 296, 318, 24, fontCaption, muted, 0, func() string {
			if m.last.IsZero() {
				return "마지막 조회 기록 없음"
			}
			return "마지막 조회  " + m.last.In(flowZone).Format("01/02 15:04") + "  ·  한국 시간"
		})
		p.dynamic(796, 332, 318, 32, fontBody, ink, 0, func() string {
			if m.rule.Keyword == "" {
				return "저장한 조건 없음"
			}
			return "제목에 ‘" + m.rule.Keyword + "’ 포함"
		})
		p.card(774, 426, 362, 224)
		p.title(796, 448, 318, "이 PC에서만 알림")
		p.caption(796, 490, 318, 48, "트레이에서도 변경된 시간을 확인합니다. 종일 일정은 제외됩니다.")
		p.caption(796, 558, 318, 70, "일정당 한 번 알립니다. 메일은 직접 보내세요.")
	})
	reset()
	return func() {
		if m.prefill != "" {
			keyword.set(m.prefill)
			m.prefill = ""
			enable.setChecked(true)
			keyword.SetFocus()
		}
	}
}
