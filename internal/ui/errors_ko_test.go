package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"sinsulhardworker/internal/ai"
	"sinsulhardworker/internal/connector/flow"
	"sinsulhardworker/internal/domain"
	"sinsulhardworker/internal/remote/pbclient"
	"sinsulhardworker/internal/report/dual"
	"sinsulhardworker/internal/report/xlsx"
	"sinsulhardworker/internal/store/sqlite"
	syncengine "sinsulhardworker/internal/sync"
	"sinsulhardworker/internal/updater"
)

func TestSyncValidationMessages(t *testing.T) {
	if got := FriendlyErrorKO("", domain.ErrPocketBaseHTTPS); got != "보안을 위해 외부 PocketBase 서버는 https:// 주소만 사용할 수 있습니다." {
		t.Fatal(got)
	}
	if got := FriendlyErrorKO("", syncengine.ErrPayloadTooLarge); !strings.Contains(got, "2 MiB") {
		t.Fatal(got)
	}
	for _, err := range []error{syncengine.ErrTemplateTooLarge, errors.New("invalid template extension"), errors.New("template data is empty")} {
		got := FriendlyErrorKO("", step("회사 템플릿을 앱 폴더에 저장하지 못했습니다.", err))
		assertKorean(t, got)
		if !strings.HasPrefix(got, "회사 템플릿을 앱 폴더에 저장하지 못했습니다. ") || strings.HasSuffix(got, "잠시 후 다시 시도해 주세요.") {
			t.Fatal(got)
		}
	}
	for _, s := range []string{templateCopyNote, templatesSaved, templateUploadFailed, templateUploadContext} {
		assertKorean(t, s)
	}
}

// latinWord finds English words that must not reach the user. Allowed
// technical tokens are removed first.
var latinWord = regexp.MustCompile(`[A-Za-z]{3,}`)
var allowed = strings.NewReplacer("API", "", "GitHub", "", "owner/repo", "", "HH:MM", "", "YYYY-MM-DD", "", "xlsx", "", "DPAPI", "", "AI", "")

func assertKorean(t *testing.T, got string) {
	t.Helper()
	if got == "" || !hasHangul(got) {
		t.Fatalf("not Korean: %q", got)
	}
	if w := latinWord.FindString(allowed.Replace(got)); w != "" {
		t.Fatalf("English word %q leaked into %q", w, got)
	}
}

// Screen text of the Flow, journal, review and history pages. Product and
// key names are the only Latin words.
func TestScreenTextKO(t *testing.T) {
	names := strings.NewReplacer("PocketBase", "", "Flow", "", "Ctrl+Enter", "")
	for _, s := range []string{
		listLoading, flowGateTitle, flowGateIsolated, flowGateDisabled, flowGateLogin, flowOpenSettings,
		flowDirectPill, flowServerPill, flowOfflinePill, flowNoEvents, flowNoRooms, flowNoProjects, flowPickEvent,
		flowChatCue, flowJournalAdded, flowSyncing, flowSynced, flowRefreshing, flowReloaded,
		memoToday, memoSaving, memoSaved, memoSaveFailed, draftResume, workAdded, routineSaved, routineDeleted,
		reviewBlocking, reviewRowsUsed, reviewRowsOver, reviewRowEditing, historyImportedAt, historyEdit, historyJournals, historyBooks, splitFailed, journalEdit, reopenNoCompany, reopenNoPersonal, reopenFailed, reopened, reopenedEdited, reviewNoFindings, reviewSavedPill, reviewHistory,
		historyImport, historyImported, historySkipped, historyArchived, historyUnsent, historyPersonal, historyNoCompany, historyMissing,
		journalView, journalMemo, journalDateBad, reportsRestored, reportsLoading, reportsNone, reportsInterrupted,
		historyNotes, historySaved, historyOpenDay, historyReports, historyNoReport,
		exportSaved, exportAgainTitle, exportAgainBody, exportAgainYes, exportAgainNo, exportAgainAsk,
		exportHistoryPending, exportHistoryRetry, exportHistoryDone, exportsRecovered, exportsRecoverFailed,
		exportCleanupPending, exportUploaded, exportUploadHeld,
	} {
		assertKorean(t, names.Replace(s))
	}
	// The review list shows the severity in its own column.
	w := dual.Warning{Code: "slot_overflow", Severity: dual.SeverityWarn, Field: "today"}
	if got := warningTextKO(w); strings.HasPrefix(got, "[") || warningKO(w) != "[경고] "+got {
		t.Fatal(got)
	}
}

// Cue banners, captions and input errors of the work, routine, Flow and
// settings forms. Date and time patterns, product names and address schemes
// are the only Latin text.
func TestFormTextKO(t *testing.T) {
	names := strings.NewReplacer("Flow", "", "URL", "", "https://", "", "http://", "")
	for _, s := range []string{
		trayAlwaysNote, templateStoredKO, clearLabel, cueEventTitle, cueMemo, cuePostTitle, cuePostBody,
		cueEmail, cueBucket, cueNewKey, cueFileName, cueCategory, cueProject, cueTask, cueRowNote, cueMisc, cueNoMemo,
		workTitleMissing, workDateInvalid, workTimeInvalid, routineNameMissing, routineTimeInvalid, routinePreInvalid,
		routineNoWeekday, eventCalendarMissing, eventTitleMissing, eventDateInvalid, eventTimeInvalid, eventEndBeforeStart,
		flowURLInvalid, invalidShort("FlowBaseURL"),
	} {
		assertKorean(t, names.Replace(s))
	}
	if cueDate != "YYYY-MM-DD" || cueTime != "HH:MM" {
		t.Fatal("date and time cue banners")
	}
	// Separate messages: a time error never mentions a date, and each
	// routine problem has its own.
	if strings.Contains(workTimeInvalid, "날짜") || strings.Contains(workTimeInvalid, "YYYY") || strings.Contains(eventTimeInvalid, "YYYY") {
		t.Fatal("time error mentions a date")
	}
	seen := map[string]bool{}
	for _, s := range []string{routineNameMissing, routineTimeInvalid, routinePreInvalid, routineNoWeekday} {
		if seen[s] {
			t.Fatal("shared routine message", s)
		}
		seen[s] = true
	}
}

func TestUpdaterKO(t *testing.T) {
	const mb = 1 << 20
	for _, tc := range []struct {
		p    updater.Progress
		want string
	}{
		{updater.Progress{Stage: updater.Checking}, "업데이트 확인 중..."},
		{updater.Progress{Stage: updater.Downloading}, "업데이트 다운로드 중..."},
		{updater.Progress{Stage: updater.Downloading, BytesDone: 744 * mb / 100, BytesTotal: 177 * mb / 10}, "업데이트 다운로드 중... 42% (7.4 / 17.7 MB)"},
		{updater.Progress{Stage: updater.Downloading, BytesDone: mb / 2, BytesTotal: -1}, "업데이트 다운로드 중... 0.5 MB"},
		{updater.Progress{Stage: updater.Verifying}, "서명 및 무결성 검증 중..."},
		{updater.Progress{Stage: updater.Applying}, "업데이트 적용 및 재시작 중..."},
	} {
		if got := updateProgressKO(tc.p); got != tc.want {
			t.Errorf("%+v: got %q, want %q", tc.p, got, tc.want)
		}
	}
	if got := updateErrorKO(fmt.Errorf("download: %w", context.Canceled), true, false); got != "업데이트 설치를 취소했습니다." {
		t.Fatal(got)
	}
	if got := updateErrorKO(updater.ErrVersion, false, true); got != "" {
		t.Fatal(got)
	}
	for _, msg := range []string{
		updateCheck, updateInstall, updateCancel, updateCanceling, updateConfirm, updateNoKey,
		updateIsolated, updateRepoFailed, updateAvailableKO("v0.3.5"),
		updateErrorKO(context.DeadlineExceeded, true, false),
		updateErrorKO(errors.New("release asset unavailable (HTTP 404)"), false, false),
		updateErrorKO(errors.New("unexpected raw failure"), true, false),
		updateErrorKO(updater.ErrSignature, true, false), updateErrorKO(updater.ErrChecksum, true, false),
		updateErrorKO(updater.ErrArchive, true, false),
	} {
		assertKorean(t, msg)
	}
}

func TestFriendlyErrorKO(t *testing.T) {
	_, openEmpty := os.Open("")
	_, openMissing := os.Open(`C:\definitely\missing\file.xlsx`)
	cases := []struct {
		err  error
		want string
	}{
		{openEmpty, "파일 경로를 먼저 선택해 주세요."},
		{openMissing, "지정한 파일 또는 폴더를 찾을 수 없습니다."},
		{errors.New("open : The system cannot find the file specified."), "지정한 파일 또는 폴더를 찾을 수 없습니다."},
		{&os.PathError{Op: "open", Path: "x", Err: os.ErrPermission}, "파일 또는 폴더 접근 권한이 없습니다."},
		{&os.PathError{Op: "open", Path: "x", Err: syscall.Errno(32)}, "다른 프로그램에서 열려"},
		{fmt.Errorf("wrap: %w", context.DeadlineExceeded), "요청 시간이 초과되었습니다. 잠시 후 다시 시도해 주세요."},
		{&ai.APIError{Provider: "openai", StatusCode: 401}, "API 인증에 실패했습니다. 설정에서 API 키를 확인해 주세요."},
		{&ai.APIError{Provider: "gemini", StatusCode: 403}, "API 인증에 실패했습니다. 설정에서 API 키를 확인해 주세요."},
		{fmt.Errorf("openai: %w", &ai.APIError{StatusCode: 429}), "API 요청 한도를 초과했습니다. 잠시 후 다시 시도해 주세요."},
		{&net.DNSError{Err: "no such host", Name: "api.example"}, "네트워크 연결을 확인해 주세요."},
		{fmt.Errorf("read: %w", io.ErrUnexpectedEOF), "네트워크 연결을 확인해 주세요."},
		{fmt.Errorf("export: %w", dual.ErrBlocked), "비공개 메모 내용이 회사 보고서에 포함되어 저장이 차단되었습니다. 검토 후 수정해 주세요."},
		{updater.ErrVersion, "이미 최신 버전"},
		{updater.ErrSignature, "서명"},
		{errors.New("release download failed"), "네트워크 연결을 확인해 주세요."},
		{errors.New("invalid repository"), "owner/repo"},
		{fmt.Errorf("%w: C:\\out\\a.xlsx", xlsx.ErrExists), "같은 이름의 파일"},
		{errors.New("xlsx: template zip: zip: not a valid zip file"), "올바른 엑셀(.xlsx) 파일이 아닙니다."},
		{errors.New("database is locked (5) (SQLITE_BUSY)"), "사용 중"},
		{errors.New("expected HH:MM"), "HH:MM"},
		{errors.New("something nobody anticipated"), fallbackKO},
		{ko("업무 제목을 입력해 주세요."), "업무 제목을 입력해 주세요."},
	}
	for _, c := range cases {
		got := friendlyErrorKO("", c.err)
		if !strings.Contains(got, c.want) {
			t.Errorf("%v: got %q, want %q", c.err, got, c.want)
		}
		assertKorean(t, got)
	}
	got := friendlyErrorKO("", step("템플릿을 검사하지 못했습니다.", openMissing))
	if got != "템플릿을 검사하지 못했습니다. 지정한 파일 또는 폴더를 찾을 수 없습니다." {
		t.Fatal(got)
	}
	if got := friendlyErrorKO("업데이트를 확인하지 못했습니다.", errors.New("boom")); !strings.HasPrefix(got, "업데이트를 확인하지 못했습니다.") {
		t.Fatal(got)
	}
	assertKorean(t, FriendlyErrorKO("시작하지 못했습니다.", errors.New("choose one operation")))
	if friendlyErrorKO("", nil) != "" {
		t.Fatal("nil error must be silent")
	}
}

func TestPocketBaseErrorsKO(t *testing.T) {
	for code, want := range map[int]string{400: "비밀번호", 401: "로그인", 403: "권한", 404: "서버 주소", 429: "요청", 502: "재시작", 503: "재시작", 524: "초과", 500: "서버"} {
		got := friendlyErrorKO("", fmt.Errorf("wrap: %w", &pbclient.APIError{Status: code, Message: "서버 raw response"}))
		assertKorean(t, got)
		if !strings.Contains(got, want) {
			t.Errorf("%d: %s", code, got)
		}
	}
	keysErr := &pbclient.APIError{Status: 503, Path: "/api/shw/keys", Message: "raw", Data: map[string]any{"code": "shw_keys_encryption_required"}}
	if got := friendlyErrorKO("", keysErr); !strings.Contains(got, "암호화") {
		t.Errorf("keys encryption: %s", got)
	} else {
		assertKorean(t, got)
	}
	for _, err := range []error{syncengine.ErrUnauthorized, syncengine.ErrAuthNeeded, syncengine.ErrConflict, sqlite.ErrAccountMismatch, pbclient.ErrNotAuthenticated, errors.New("invalid PocketBase URL"), errors.New("pbclient: identity and password are required"), errors.New("template SHA-256 mismatch"), errors.New("pbclient: network offline")} {
		got := friendlyErrorKO("", err)
		assertKorean(t, got)
		if got == fallbackKO {
			t.Errorf("no mapping for %v", err)
		}
	}
}

func TestWarningsKO(t *testing.T) {
	for _, w := range []dual.Warning{
		{Code: "privacy_leak", Severity: dual.SeverityBlock, Field: "today[0].task", Message: `possible private content "연봉" (denylist match) in company report`},
		{Code: "enum_mismatch", Severity: dual.SeverityWarn, Field: "tomorrow[2].category", Message: `"개발" is not in the template dropdown (A, B); cleared`},
		{Code: "enum_normalized", Severity: dual.SeverityInfo, Field: "issues[1].column_d", Message: `"오전 " normalized to "오전"`},
		{Code: "slot_overflow", Severity: dual.SeverityWarn, Field: "today", Message: "today has 9 rows but the template holds 8; extra rows will be dropped"},
		{Code: "carry_unresolved", Severity: dual.SeverityInfo, Field: "carry", Message: `yesterday's planned item "보고서" is not in today's report; confirm it is finished or still planned`},
		{Code: "template_drift", Severity: dual.SeverityWarn, Message: "writable slot C6 contains formula =A1 and will be left untouched"},
		{Code: "offline", Severity: dual.SeverityInfo, Message: "no AI provider configured; deterministic drafts generated"},
		{Code: "unknown_future_code", Severity: dual.SeverityWarn, Message: "future english"},
	} {
		assertKorean(t, warningKO(w))
	}
	if got := warningKO(dual.Warning{Code: "privacy_leak", Severity: dual.SeverityBlock, Field: "today[0].task", Message: `possible private content "연봉" (denylist match)`}); !strings.Contains(got, "[차단] 오늘 1행 업무 내용") || !strings.Contains(got, "연봉") {
		t.Fatal(got)
	}
	for _, w := range []xlsx.Warning{{Code: "slot_overflow", Table: "today"}, {Code: "formula_protected", Cell: "C6"}, {Code: "empty_task", Table: "issues", Cell: "C20"}, {Code: "x"}} {
		assertKorean(t, xlsxWarningKO(w))
	}
	for _, s := range []string{
		"protected cell D3 has no formula in the template",
		"dateCell B3 is inside a merged range but is not its anchor",
		`lookup sheet "목록" not found`,
		"validation list for category (B6) differs from lookup \"cat\"",
		"no dropdown validation on B6 for category; using lookup \"cat\"",
		"something new",
	} {
		assertKorean(t, driftKO(s))
	}
	if got := driftKO("lookup project: column header \"프로젝트\" not found"); got != "목록 시트에서 프로젝트 값을 읽지 못했습니다." {
		t.Fatal(got)
	}
}

func TestTemplateSummaryKO(t *testing.T) {
	m := xlsx.DefaultMapping()
	info := &xlsx.TemplateInfo{
		Mapping:     m,
		Merges:      map[string][]string{m.Sheet: {"A1:E1", "A32:E32"}},
		Enums:       map[string][]string{xlsx.FieldProject: {"사업가", "사업나", "기타"}},
		Validations: make([]xlsx.ValidationInfo, 6),
	}
	got := templateSummaryKO(info)
	for _, want := range []string{"템플릿 정상", "시트 '일일보고'", "오늘/내일/이슈 8 / 5 / 4칸", "기타 A32:E32", "날짜 A3, 작성자 C3", "프로젝트 목록 3개", "드롭다운 6개"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary %q lacks %q", got, want)
		}
	}
	info.Drift = []string{"protected cell D3 has no formula in the template"}
	if got := templateSummaryKO(info); !strings.HasPrefix(got, "템플릿 확인 필요 1건 · 보호할 셀(D3)") || !strings.Contains(got, "8 / 5 / 4칸") {
		t.Fatal(got)
	}
}

func TestIntegrationErrorsKO(t *testing.T) {
	for _, tc := range []struct {
		path   string
		status int
		want   string
	}{
		{"s3/upload", 412, "콘솔"}, {"s3/upload", 409, "등록되지 않은"}, {"s3/upload", 413, "50"}, {"s3/download", 400, "키"}, {"signals/ack", 409, "알림"}, {"watchers/run", 409, "게시판"}, {"flow/items", 503, "연동"}, {"flow/publish", 412, "연동"},
	} {
		got := FriendlyErrorKO("", errors.Join(syncengine.ErrConflict, &pbclient.APIError{Path: "/api/shw/" + tc.path, Status: tc.status, Message: "private upstream response"}))
		assertKorean(t, got)
		if !strings.Contains(got, tc.want) {
			t.Error(tc, got)
		}
	}
	for _, err := range []error{syncengine.ErrFlowNotConfigured, errors.New("file exceeds 50 MiB"), pbclient.ValidateS3Key("../bad"), errors.New("Flow HTTP 503"), errors.New("invalid signal acknowledgement"), errors.New("missing Flow API key")} {
		got := FriendlyErrorKO("", err)
		assertKorean(t, got)
		if got == fallbackKO {
			t.Error(err)
		}
	}
}

func TestFlowErrorsKO(t *testing.T) {
	for _, tc := range []struct {
		want string
		errs []error
	}{
		{"Flow API 키 인증에 실패했습니다. 설정에서 개인 API 키를 확인해 주세요.", []error{flow.ErrUnauthorized, errors.New("UNAUTHORIZED_ERROR"), &pbclient.APIError{Status: 502, Data: map[string]any{"code": "flow_auth_failed"}}}},
		{"현재 Flow 요금제 또는 API 키 권한으로 사용할 수 없는 기능입니다.", []error{flow.ErrForbidden, errors.New("FORBIDDEN_ERROR"), &pbclient.APIError{Status: 502, Data: map[string]any{"code": "flow_auth_failed", "flowCode": "FORBIDDEN_ERROR"}}}},
		{"Flow API 요청 한도를 초과했습니다. 잠시 후 다시 시도해 주세요.", []error{flow.ErrRateLimited, errors.New("Flow HTTP 429"), &pbclient.APIError{Path: "/api/shw/flow/chats", Status: 429}}},
		{"요청한 Flow 채팅방 또는 일정을 찾을 수 없습니다.", []error{
			&pbclient.APIError{Path: "/api/shw/flow/chats/9/messages", Status: 404, Data: map[string]any{"code": "flow_not_found"}},
			fmt.Errorf("wrap: %w", &pbclient.APIError{Path: "/api/shw/flow/calendar/events", Status: 404, Data: map[string]any{"code": "flow_not_found"}}),
		}},
	} {
		for _, err := range tc.errs {
			got := FriendlyErrorKO("", err)
			if got != tc.want {
				t.Fatal(got)
			}
			assertKorean(t, strings.ReplaceAll(got, "Flow", ""))
		}
	}
}
