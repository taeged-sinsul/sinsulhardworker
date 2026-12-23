package ui

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rodrigocfd/windigo/co"
	"github.com/rodrigocfd/windigo/win"
	"golang.org/x/sys/windows"
	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	platform "sinsulhardworker/internal/platform/windows"
	"sinsulhardworker/internal/remote/pbclient"
	"sinsulhardworker/internal/report/xlsx"
)

func (p *page) integrations() {
	p.cols = []span{{248, 564}, {580, 1136}}
	p.yb = 480
	p.heading(248, 22, 284, "연동 · 파일")
	var tabs []*control
	p.selectGroup = func(i int) {
		for n, b := range tabs {
			b.selected = i == n
			b.InvalidateRect(nil, false)
		}
		p.show(i + 1)
		p.refresh()
	}
	p.with(anchorAuto, span{contentL, contentR}, func() {
		tabs = p.tabBar(248, 64, 888, []string{"받은 알림", "클라우드", "활동 로그"}, []int{104, 96, 96}, p.selectGroup)
	})
	tabs[0].selected = true
	p.group = 1
	p.active = 1
	inbox := p.inbox()
	p.group = 2
	files := p.cloudArchive()
	p.group = 3
	logs := p.activity()
	p.refresh = func() { []func(){inbox, files, logs}[p.active-1]() }
}

// perform runs work off the window thread, one operation per page at a time.
// Snapshot form values before dispatch: all control access happens on the
// window thread. It shows progress while work runs, then done or onErr runs
// and the result is a success toast (msg) or a fault toast. An empty progress
// keeps a background reload quiet; an empty msg reports nothing on success.
func (p *page) perform(progress string, work func(context.Context) (string, error), done func(), onErr func(error)) {
	if p.keyMissing || p.linkBusy {
		return
	}
	owner, group := p.tab, p.active
	p.linkBusy = true
	if progress != "" {
		p.progress(progress)
	}
	p.background(func() func() {
		ctx, cancel := context.WithTimeout(p.ctx, 2*time.Minute)
		defer cancel()
		msg, err := work(ctx)
		return func() {
			p.linkBusy = false
			if p.pages[owner] != p {
				if progress != "" && p.status == progress && p.statusTone == toneBusy {
					p.notify(toneNone, "")
				}
				return
			}
			if err == nil && done != nil {
				done()
			}
			if err != nil && onErr != nil {
				onErr(err)
			}
			if p.finished != nil {
				p.finished()
			}
			if p.tab == owner && p.finished == nil {
				p.refresh()
			}
			// Replace our progress text even after navigation, but never overwrite a newer operation.
			if (p.tab != owner || p.active != group) && p.status != progress {
				return
			}
			switch {
			case err != nil:
				p.fault(err)
			case msg != "":
				p.success(msg)
			case progress != "" && p.status == progress:
				// Nothing to report: clear the progress toast.
				p.notify(toneNone, "")
			}
		}
	})
}

func (p *app) directFlow(s domain.AppSettings) *flow.DirectClient {
	return &flow.DirectClient{BaseURL: s.FlowBaseURL, ItemsPath: "/items", PublishPath: "/publish", Credentials: platform.Credentials{Store: p.store}}
}

type inboxEntry struct {
	id, label, title, body, project, url string
	sig                                  domain.Signal
}

func signalEntry(sig domain.Signal) inboxEntry {
	var data struct {
		Excerpt, Notes, Summary, Body, Text string
		Event                               flow.Item
	}
	_ = json.Unmarshal([]byte(sig.PayloadJSON), &data)
	body := strings.TrimSpace(strings.Join([]string{data.Excerpt, data.Notes, data.Summary, data.Body, data.Text, data.Event.Summary}, "\n"))
	if body == "" {
		body = sig.Title
	}
	label := map[string]string{"done": "완료", "dismissed": "무시"}[sig.Status]
	if label == "" {
		label = "서버"
		if sig.SignalType == pbclient.SignalTypeWatcherMatch {
			label = "게시판"
		}
	}
	return inboxEntry{id: "signal:" + sig.ID, label: label, title: sig.Title, body: body, project: sig.TargetProject, url: sig.SourceURL, sig: sig}
}

func (p *page) inbox() func() {
	p.card(248, 116, 316, 534)
	p.title(266, 134, 270, "게시판 · Flow")
	list := p.list(266, 172, 280, 396, []string{"구분", "제목"}, 76, 0)
	list.empty = "받은 항목이 없습니다"
	p.card(580, 116, 556, 534)
	p.title(600, 134, 300, "메모 · 초안")
	p.label(600, 172, 88, "제목")
	title := p.edit(694, 172, 422, fieldH, "").cue("회의 또는 공지 제목")
	p.label(600, 218, 88, "프로젝트")
	project := p.edit(694, 218, 422, fieldH, p.settings.FlowDefaultProject).cue("게시 대상 프로젝트")
	body := p.edit(600, 266, 516, 244, "")
	p.caption(600, 520, 516, 24, "초안 작성 시 메모를 AI에 전송합니다.")
	var rows []inboxEntry
	var events []flow.Item
	var current inboxEntry
	var attachment, publish *control
	load := func(v inboxEntry) {
		current = v
		title.set(v.title)
		body.set(v.body)
		if v.project == "" {
			v.project = p.settings.FlowDefaultProject
		}
		project.set(v.project)
		attachment.EnableWindow(p.Engine != nil && len(v.sig.AttachmentKeys) > 0)
	}
	list.change = func() {
		if i := list.selectedRow(); i >= 0 && i < len(rows) && current.id != rows[i].id {
			load(rows[i])
		}
	}
	watch := p.button(266, 594, 130, "게시판 확인", false, func() {
		if p.Engine == nil {
			return
		}
		p.perform("게시판 확인 중…", func(ctx context.Context) (string, error) {
			runErr := p.Engine.RunWatchers(ctx)
			_, err := p.Engine.PullSignals(ctx)
			return "게시판을 확인했습니다.", errors.Join(runErr, err)
		}, nil, nil)
	})
	p.button(406, 594, 140, "새로고침", false, func() {
		s := p.settings
		var next []flow.Item
		p.perform("받은 항목 확인 중…", func(ctx context.Context) (string, error) {
			var signalErr, err error
			if p.Engine != nil && p.Engine.LoggedIn() {
				_, signalErr = p.Engine.PullSignals(ctx)
			}
			if !p.Isolated && p.Engine != nil {
				switch s.FlowMode {
				case domain.FlowDirect:
					next, err = p.directFlow(s).FetchItems(ctx)
				case domain.FlowPocketBase:
					next, err = p.Engine.FlowItems(ctx, s.FlowDefaultProject)
				}
			}
			return "받은 항목을 갱신했습니다.", errors.Join(err, signalErr)
		}, func() { events = next }, func(err error) { list.failed(err) })
	})
	// 게시 is the one primary action of this view; drafting and copying help.
	p.button(600, 560, 134, "AI 초안", false, func() {
		s, entry := p.settings, current
		in := ai.AssistRequest{Title: title.value(), RawNotes: body.value(), Kind: ai.MeetingMinutes, SourceURL: entry.url}
		if in.Title == "" && in.RawNotes == "" {
			p.warn(ko("제목이나 회의 메모를 입력해 주세요."))
			return
		}
		if entry.sig.SignalType == pbclient.SignalTypeWatcherMatch {
			in.Kind = ai.NoticeBriefing
			// Keep storage paths and routing metadata out of the prompt.
			data, _ := json.Marshal(map[string]string{"공지": entry.body})
			in.PayloadJSON = string(data)
			if in.RawNotes == entry.body {
				in.RawNotes = ""
			}
		}
		originalTitle, originalBody := title.text(), body.text()
		var draft ai.AssistDraft
		p.perform("초안 작성 중…", func(ctx context.Context) (string, error) {
			var client ai.Client
			if !p.Isolated {
				client, _ = buildAIClient(p.store, s)
			}
			var err error
			draft, err = ai.DraftAssist(ctx, client, in)
			if err != nil && client != nil && ctx.Err() == nil {
				draft, err = ai.DraftAssist(ctx, nil, in)
			}
			if draft.Offline {
				return "오프라인 초안을 작성했습니다.", err
			}
			return "초안을 작성했습니다.", err
		}, func() {
			if current.id == entry.id && title.text() == originalTitle && body.text() == originalBody {
				title.set(draft.Title)
				body.set(draft.Body)
			}
		}, nil)
	})
	p.button(744, 560, 142, "복사", false, func() {
		text := body.text()
		p.perform("복사 중…", func(context.Context) (string, error) {
			return "클립보드에 복사했습니다.", copyText(p.main, text)
		}, nil, nil)
	})
	attachment = p.button(896, 560, 150, "첨부 저장", false, func() {
		// Attachments always go to <data>/attachments; no folder is asked for.
		sig, bucket, dir := current.sig, p.settings.S3Bucket, domain.PathsFor(p.DataDir).AttachmentsDir()
		p.perform("첨부 저장 중…", func(ctx context.Context) (string, error) {
			return attachmentsSaved + "  ·  " + dir, p.saveAttachments(ctx, sig, bucket, dir)
		}, nil, nil)
	})
	attachment.EnableWindow(false)
	p.button(600, 604, 134, "새 메모", false, func() { list.selectRow(-1); load(inboxEntry{id: "notes"}) })
	p.right(func() {
		publish = p.button(982, 604, 134, "Flow 게시", true, func() {
			if p.Isolated || p.Engine == nil || p.linkBusy {
				return
			}
			s := p.settings
			in := flow.PublishRequest{Title: title.value(), ProjectRef: project.value(), Body: body.value()}
			if in.Title == "" || in.ProjectRef == "" || in.Body == "" {
				p.warn(ko("제목, 프로젝트, 본문을 입력해 주세요."))
				return
			}
			if !p.confirm(fmt.Sprintf("‘%s’ 프로젝트에 ‘%s’ 제목으로 현재 본문을 게시할까요?", in.ProjectRef, in.Title)) {
				return
			}
			raw, _ := json.Marshal(in)
			in.IdempotencyKey = fmt.Sprintf("%x", sha256.Sum256(raw))
			p.perform("게시 중…", func(ctx context.Context) (string, error) {
				var err error
				var receipt flow.PublishReceipt
				switch s.FlowMode {
				case domain.FlowDirect:
					receipt, err = p.directFlow(s).Publish(ctx, in)
				case domain.FlowPocketBase:
					receipt, err = p.Engine.FlowPublish(ctx, in)
				default:
					return "", ko("설정에서 연동 방식을 선택해 주세요.")
				}
				if err == nil && s.FlowMode == domain.FlowDirect {
					_ = p.Engine.RecordActivity(ctx, domain.ActivityLog{Category: "flow", Action: "publish", Title: in.Title})
				}
				if err == nil && receipt.Duplicate {
					return "이미 게시된 내용입니다.", nil
				}
				return "게시했습니다.", err
			}, nil, nil)
		})
	})
	return func() {
		watch.EnableWindow(!p.Isolated && p.Engine != nil && p.Engine.LoggedIn())
		publish.EnableWindow(!p.Isolated && p.Engine != nil && p.settings.FlowMode != domain.FlowDisabled)
		signals, err := p.store.ListSignals()
		if err != nil {
			p.fault(err)
			return
		}
		rows = nil
		for _, sig := range signals {
			rows = append(rows, signalEntry(sig))
		}
		if p.settings.FlowMode != domain.FlowDisabled {
			for _, v := range events {
				rows = append(rows, inboxEntry{id: "flow:" + v.ID, label: "Flow", title: v.Title, body: v.Summary, url: v.URL, project: v.Project})
			}
		}
		var cells [][]string
		selected := -1
		for i, v := range rows {
			if v.id == current.id {
				selected = i
			}
			cells = append(cells, []string{v.label, v.title})
		}
		if current.id == "" && len(rows) > 0 && body.value() == "" && title.value() == "" {
			selected = 0
			load(rows[0])
		}
		list.rows(cells, selected)
	}
}

func copyText(owner win.HWND, text string) error {
	data, err := windows.UTF16FromString(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n"))
	if err != nil {
		return err
	}
	raw, err := binary.Append(nil, binary.LittleEndian, data)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	clip, err := win.OpenClipboard(owner)
	if err != nil {
		return err
	}
	defer clip.CloseClipboard()
	if err = clip.EmptyClipboard(); err != nil {
		return err
	}
	return clip.SetClipboardData(co.CF_UNICODETEXT, raw)
}

// saveAttachments downloads the attachments of sig into dir, creating it as
// needed. Names are checked so a file never leaves dir, and an existing file
// is never overwritten.
func (p *page) saveAttachments(ctx context.Context, sig domain.Signal, bucket, dir string) error {
	var payload pbclient.WatcherMatchPayload
	_ = json.Unmarshal([]byte(sig.PayloadJSON), &payload)
	for _, key := range sig.AttachmentKeys {
		target, name, sha := bucket, filepath.Base(key), ""
		for _, a := range payload.S3Keys {
			if a.Key == key {
				if a.Bucket != "" {
					target = a.Bucket
				}
				if a.Filename != "" {
					name = a.Filename
				}
				sha = a.SHA256
				break
			}
		}
		if !domain.IsPortableFilename(name) {
			return ko("첨부파일 이름이 올바르지 않습니다.")
		}
		b, err := p.Engine.DownloadS3(ctx, target, key)
		if err != nil {
			return err
		}
		if sha != "" && !strings.EqualFold(sha, fmt.Sprintf("%x", sha256.Sum256(b))) {
			return ko("첨부파일이 손상되어 저장하지 않았습니다.")
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return step("첨부파일 폴더를 만들지 못했습니다.", err)
		}
		out, err := createNew(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		_, err = out.Write(b)
		if err = errors.Join(err, out.Close()); err != nil {
			os.Remove(out.Name())
			return err
		}
	}
	return nil
}

// createNew creates path exclusively. When the name is taken it tries
// name_2.ext, name_3.ext and so on, so an existing file is never replaced.
func createNew(path string) (*os.File, error) {
	for n := 1; n < 10000; n++ {
		out, err := os.OpenFile(xlsx.Candidate(path, n), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if !errors.Is(err, fs.ErrExist) {
			return out, err
		}
	}
	return nil, fmt.Errorf("no free file name for %s", path)
}

func (p *page) activity() func() {
	var list *control
	p.with(anchorFill, span{contentL, contentR}, func() {
		p.card(248, 116, 888, 534)
		list = p.list(268, 180, 848, 448, []string{"시간", "분류", "작업", "상태", "제목"}, 150, 100, 150, 86, 0)
	})
	list.empty = "아직 활동 기록이 없습니다"
	p.title(268, 138, 260, "최근 활동")
	p.right(func() {
		p.button(996, 132, 120, "새로고침", false, func() {
			p.perform("활동 기록 확인 중…", func(ctx context.Context) (string, error) {
				if p.Engine != nil && p.Engine.LoggedIn() {
					return "활동 기록을 갱신했습니다.", p.Engine.PullLogs(ctx)
				}
				return "이 PC의 활동 기록을 불러왔습니다.", nil
			}, nil, func(err error) { list.failed(err) })
		})
	})
	labels := map[string]string{"signal": "서버 알림", "flow": "Flow", "s3": "S3", "alarm": "알림", "journal": "일지", "report": "보고서", "sync": "동기화", "system": "시스템", "ok": "성공", "error": "오류", "warn": "주의", "watcher_match": "게시판 새 글", "ack_done": "완료 확인", "ack_dismissed": "무시 확인", "ack_delivered": "수신 확인", "watcher_error": "게시판 오류", "done": "완료", "dismissed": "무시", "save": "저장", "archive": "보관", "publish": "게시", "upload": "업로드", "download": "내려받기", "run": "실행", "ack": "확인", "emit": "발송"}
	label := func(k string) string {
		if v := labels[k]; v != "" {
			return v
		}
		return "기타"
	}
	return func() {
		logs, err := p.store.ListActivityLogs(300)
		if err != nil {
			p.fault(err)
			return
		}
		var cells [][]string
		for _, l := range logs {
			cells = append(cells, []string{l.CreatedAt.Local().Format("01-02 15:04:05"), label(l.Category), label(l.Action), label(l.Status), l.Title})
		}
		list.rows(cells, -1)
	}
}
