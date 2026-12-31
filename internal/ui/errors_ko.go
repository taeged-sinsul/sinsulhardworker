package ui

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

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

// Every message that reaches the status bar, a message box or the review
// panel goes through this file. Raw Go, Win32, HTTP, SQLite, Excelize or AI
// error text must never be shown to the user.

// koError is a message already written for the user.
type koError string

func (e koError) Error() string { return string(e) }

// ko returns an error whose text is shown to the user unchanged.
func ko(msg string) error { return koError(msg) }

// stepError tells the user which step failed, e.g. "개인 템플릿을 읽지 못했습니다."
type stepError struct {
	step string
	err  error
}

func (e *stepError) Error() string { return e.step + ": " + e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

// step wraps err with a Korean description of the failed step.
func step(what string, err error) error {
	if err == nil {
		return nil
	}
	return &stepError{what, err}
}

const fallbackKO = "작업을 완료하지 못했습니다. 입력한 내용과 파일을 확인한 뒤 다시 시도해 주세요."

const (
	updateCheck      = "업데이트 확인"
	updateInstall    = "업데이트 설치"
	updateCancel     = "설치 취소"
	updateChecking   = "업데이트 확인 중..."
	updateCanceling  = "업데이트 설치 취소 중..."
	updateCanceled   = "업데이트 설치를 취소했습니다."
	updateConfirm    = "서명을 확인한 뒤 업데이트를 설치하고 프로그램을 다시 시작할까요?"
	updateNoKey      = "이 빌드에는 업데이트 서명 확인용 공개 키가 없어 업데이트를 확인할 수 없습니다."
	updateIsolated   = "테스트 환경에서는 업데이트를 설치할 수 없습니다."
	updateRepoFailed = "GitHub 저장소 설정을 저장하지 못했습니다."
)

func updateProgressKO(p updater.Progress) string {
	switch p.Stage {
	case updater.Downloading:
		const prefix = "업데이트 다운로드 중..."
		const mb = 1 << 20
		done := float64(p.BytesDone) / mb
		if p.BytesTotal > 0 {
			return fmt.Sprintf("%s %d%% (%.1f / %.1f MB)", prefix, p.BytesDone*100/p.BytesTotal, done, float64(p.BytesTotal)/mb)
		}
		if p.BytesDone > 0 {
			return fmt.Sprintf("%s %.1f MB", prefix, done)
		}
		return prefix
	case updater.Verifying:
		return "서명 및 무결성 검증 중..."
	case updater.Applying:
		return "업데이트 적용 및 재시작 중..."
	default:
		return updateChecking
	}
}

func updateErrorKO(err error, install, auto bool) string {
	switch {
	case errors.Is(err, updater.ErrVersion):
		if auto {
			return ""
		}
		return friendlyErrorKO("", err)
	case install && errors.Is(err, context.Canceled):
		return updateCanceled
	case install:
		return friendlyErrorKO("업데이트를 설치하지 못했습니다.", err)
	default:
		return friendlyErrorKO("업데이트를 확인하지 못했습니다.", err)
	}
}

func updateAvailableKO(version string) string {
	return "새 버전 " + version + "을(를) 설치할 수 있습니다. 설정 → 업데이트에서 설치하세요."
}

// Template settings messages. They live here, not in a *_windows.go file, so
// the Korean text checks in errors_ko_test.go compile on every platform.
const (
	// templateCopyNote discloses both the local managed copy and the
	// automatic upload, which runs even while background sync is off.
	templateCopyNote = "저장하면 선택한 파일을 앱 데이터 폴더에 사본으로 보관하므로, 원본을 삭제하거나 옮겨도 계속 동작합니다. " +
		"서버에 로그인되어 있으면 새로 바꾼 템플릿만 저장할 때 서버에도 자동으로 업로드하며, 백그라운드 자동 동기화를 꺼 두어도 업로드합니다."
	templateCopyHint      = "앱 폴더에 사본 보관 · 로그인 시 서버 업로드"
	templatesSaved        = "설정과 템플릿을 로컬과 서버에 저장했습니다."
	templateUploadFailed  = "로컬에 저장했으나 템플릿 업로드에 실패했습니다."
	templateUploadContext = "템플릿을 로컬에 저장했으나 서버에 업로드하지 못했습니다."
)

// Settings page explanations shown in ⓘ tooltips, and short status texts.
const (
	startupLabel    = "Windows 시작 시 트레이로 자동 실행"
	startupTip      = "Windows 로그인 시 트레이에서 시작합니다."
	backupTip       = "데이터 폴더에 매일 로컬 백업을 만들고 최근 7개를 보관합니다."
	dataHint        = "일지·템플릿·백업을 모두 이 폴더에 보관"
	authorHint      = "보고서에 들어갈 작성자와 기간 계산"
	isolatedTip     = "테스트 환경에서는 Windows 시작 설정과 업데이트 설치를 사용할 수 없습니다."
	apiKeyTip       = "선택한 AI의 키가 있어야 업무와 알림이 켜집니다. 빈칸은 기존 키를 유지합니다."
	apiKeyPrivacy   = "키는 이 PC에 암호화해 저장하고 로그인 시 동기화합니다. 일지 작성 시 메모와 이전 일지를 선택한 AI에 보냅니다."
	flowTip         = "서버 연결은 로그인한 계정을 사용합니다. 직접 연결 시 주소와 키를 입력하세요."
	syncScopeTip    = "로그인하면 업무와 설정을 동기화합니다. 데이터베이스 백업은 직접 올립니다."
	settingsDirtyKO = "저장하지 않은 변경 %d개"
	saveFailedChip  = "저장하지 못했습니다"
	savedStampKO    = "%s 저장됨"
	leaveAskTitle   = "저장하지 않은 설정 변경이 있습니다."
	leaveAskBody    = "다른 화면으로 이동하기 전에 변경 내용을 저장할까요?"
	leaveSaveKO     = "저장 후 이동"
	leaveDiscardKO  = "저장하지 않고 이동"
)

// Settings, cue banners and input validation of the work, routine, Flow and
// settings forms.
const (
	trayAlwaysNote   = "트레이 아이콘은 항상 표시되며, 최소화하면 트레이로 이동합니다."
	templateStoredKO = "앱 폴더에 보관됨"
	clearLabel       = "지우기"
	cueDate          = "YYYY-MM-DD"
	cueTime          = "HH:MM"
	cueEventTitle    = "일정 제목"
	cueMemo          = "메모 (선택 사항)"
	cuePostTitle     = "게시글 제목"
	cuePostBody      = "게시할 내용을 입력해 주세요"
	cueEmail         = "로그인 이메일 주소"
	cueBucket        = "영문 소문자, 숫자, 붙임표 3~63자"
	cueNewKey        = "새 키 붙여넣기"
	cueFileName      = "목록에 표시할 이름"
	cueCategory      = "업무 구분"
	cueProject       = "프로젝트"
	cueTask          = "업무 내용"
	cueRowNote       = "비고 (선택 사항)"
	cueMisc          = "기타 사항을 입력해 주세요"
	cueNoMemo        = "메모 없음"

	workTitleMissing     = "알림 제목을 입력해 주세요."
	workDateInvalid      = "기한은 YYYY-MM-DD 형식으로 입력해 주세요. 예: 2026-03-02"
	workTimeInvalid      = "알림 시간은 HH:MM 형식으로 입력해 주세요. 예: 09:30"
	routineNameMissing   = "반복 알림 이름을 입력해 주세요."
	routineTimeInvalid   = "알림 시간은 HH:MM 형식으로 입력해 주세요. 예: 09:00"
	routinePreInvalid    = "사전 알림은 0~1439 사이의 분 단위 숫자로 입력해 주세요."
	routineNoWeekday     = "요일을 하나 이상 선택해 주세요."
	eventCalendarMissing = "일정을 등록할 캘린더를 선택해 주세요."
	eventTitleMissing    = "일정 제목을 입력해 주세요."
	eventDateInvalid     = "날짜는 YYYY-MM-DD 형식으로 입력해 주세요. 예: 2026-03-02"
	eventTimeInvalid     = "시간은 HH:MM 형식으로 입력해 주세요. 예: 09:30"
	eventEndBeforeStart  = "종료 시간은 시작 시간보다 늦어야 합니다."
	// flowURLInvalid names the product and the address schemes, its only
	// Latin words.
	flowURLInvalid = "Flow 기본 URL은 https:// 주소로 입력해 주세요. 이 PC의 로컬 서버만 http:// 주소를 쓸 수 있습니다."
)

// fieldError is a Korean input error that names the form field to mark.
type fieldError struct{ field, msg string }

func (e *fieldError) Error() string { return e.msg }
func (e *fieldError) Unwrap() error { return koError(e.msg) }

// invalidField returns a fieldError for field with a Korean message.
func invalidField(field, msg string) error { return &fieldError{field, msg} }

// errField returns the form field an input error names, or "".
func errField(err error) string {
	var f *fieldError
	if errors.As(err, &f) {
		return f.field
	}
	return ""
}

// Files saved by the 연동 · 파일 page stay inside the data folder.
const (
	// attachmentsSaved is followed by the <data>/attachments folder path.
	attachmentsSaved = "첨부파일을 데이터 폴더에 저장했습니다."
	managedOutside   = "관리 파일이 데이터 폴더 밖에 있어 열지 않았습니다."
)

// Settings save and unsaved-change messages.
const (
	personalTemplateMissingAsk = "개인 템플릿(.md) 파일을 찾을 수 없습니다. 개인 템플릿 경로를 비우고 나머지 설정을 저장할까요?"
	companyTemplateMissing     = "회사 템플릿(.xlsx) 파일을 찾을 수 없습니다. 다시 선택해 주세요."
	settingsSaveBusy           = "동기화 작업이 끝난 뒤 저장해 주세요. 설정은 아직 저장되지 않았습니다."
	settingsSaveUpdating       = "업데이트를 설치하는 중에는 설정을 저장할 수 없습니다. 설정은 아직 저장되지 않았습니다."
	settingsUnsavedAsk         = "저장하지 않은 설정 변경이 있습니다. 지금 저장할까요?\n\n[예] 저장 후 이동 · [아니요] 변경 내용 버리고 이동 · [취소] 설정에 머무르기"
	templateUnsavedHint        = "설정 → 템플릿에 저장되지 않은 변경이 있습니다. [저장]을 눌러 주세요."
	templateUnsavedSuffix      = " · 저장 전"
)

// Flow screen text. Product names (Flow, PocketBase) and key names (Ctrl,
// Enter) are the only Latin words.
const (
	listLoading      = "불러오는 중…"
	flowGateTitle    = "Flow가 연결되지 않았습니다"
	flowGateIsolated = "테스트 환경에서는 외부 연결이 꺼져 있습니다."
	flowGateDisabled = "설정 → 연동에서 Flow 연결 방식을 선택해 주세요."
	flowGateLogin    = "PocketBase 서버에 로그인하면 Flow를 사용할 수 있습니다."
	flowOpenSettings = "설정 열기"
	flowDirectPill   = "PC 직접 호출"
	flowServerPill   = "PocketBase 연결됨"
	flowOfflinePill  = "연결 안 됨"
	flowNoEvents     = "이달에 표시할 일정이 없습니다."
	flowNoRooms      = "표시할 채팅방이 없습니다."
	flowNoProjects   = "표시할 프로젝트가 없습니다."
	flowPickEvent    = "일정을 선택하면 내용이 여기에 표시됩니다."
	flowChatCue      = "메시지 입력 · Ctrl+Enter로 전송"
	flowJournalAdded = "오늘 일지에 일정을 추가했습니다."
	flowSyncing      = "Flow 동기화 중…"
	flowSynced       = "Flow를 동기화했습니다."
	flowRefreshing   = "새로고침 중…"
	flowReloaded     = "최신 내용을 불러왔습니다."
)

// Journal, review and history text.
const (
	memoToday          = "오늘의 메모"
	memoSaving         = "메모 저장 중…"
	memoSaved          = "메모 자동 저장됨"
	memoSaveFailed     = "저장 실패"
	draftResume        = "검토 중인 초안 · 이어서 편집"
	workAdded          = "일회성 알림을 추가했습니다."
	routineSaved       = "반복 알림을 저장했습니다."
	routineDeleted     = "반복 알림을 삭제했습니다."
	reviewBlocking     = "저장 전 확인 필요"
	reviewRowsUsed     = "양식 %d행 중 %d행 사용"
	reviewRowsOver     = "양식 %d행보다 %d행 많음"
	reviewRowEditing   = "%d행 중 %d번째 행 편집"
	reviewNoFindings   = "확인할 항목이 없습니다."
	reviewSavedPill    = "✓ 저장됨 %s"
	reviewHistory      = "이력에서 보기"
	historyNotes       = "메모 · 완료"
	historySaved       = "저장한 일지"
	historyOpenDay     = "이 날짜 일지 열기"
	historyJournals    = "일지 폴더"
	historyBooks       = "보고서 폴더"
	splitFailed        = "저장한 일지를 새 폴더로 모두 옮기지 못했습니다. 남은 파일은 원래 자리에 있고 계속 쓸 수 있습니다."
	historyEdit        = "보고서 수정"
	journalEdit        = "저장본 수정"
	reopenNoCompany    = "이 PC에 회사 보고서 파일이 없습니다. 로그인되어 있으면 클라우드에서 받은 뒤 다시 시도해 주세요."
	reopenNoPersonal   = "이 PC에 개인 일지 파일이 없습니다. 로그인되어 있으면 클라우드에서 받은 뒤 다시 시도해 주세요."
	reopenFailed       = "저장한 일지를 열지 못했습니다."
	reopened           = "저장한 일지를 열었습니다. 고친 뒤 [새 파일로 저장]을 누르세요."
	reopenedEdited     = "엑셀에서 직접 고친 내용까지 불러왔습니다. 고친 뒤 [새 파일로 저장]을 누르세요."
	historyReports     = "보고서 %d"
	historyImport      = "지난 일지 가져오기"
	historyImported    = "일지 %d개를 가져왔습니다."
	historySkipped     = " 이미 다른 내용으로 저장된 날짜 %d개는 건너뛰었습니다."
	historyArchived    = " 클라우드에 %d개를 올렸습니다."
	historyUnsent      = " 클라우드 업로드는 %d개가 남았습니다. 같은 파일을 다시 가져오면 이어서 올립니다."
	historyImportedAt  = "가져온 일지"
	historyPersonal    = "개인 일지만 있음"
	historyNoCompany   = "회사 보고서 파일 없음"
	historyMissing     = "이 PC에 일지 파일이 없습니다.\n\n로그인되어 있으면 클라우드에서 자동으로 받아옵니다. 클라우드에도 없으면 [이 날짜 일지 열기]를 눌러 메모를 적고 다시 저장해 주세요."
	journalView        = "작성된 일지 보기"
	journalMemo        = "메모로 돌아가기"
	journalDateBad     = "날짜는 2026-01-31처럼 입력해 주세요."
	reportsLoading     = "저장했던 일지를 받는 중입니다… %d/%d"
	reportsNone        = "클라우드에 받을 일지가 더 없습니다."
	reportsInterrupted = "일지 받기가 중단됐습니다. %d개를 받았고 나머지는 잠시 후 이어서 받습니다."
	reportsRestored    = "저장했던 일지와 보고서 파일 %d개를 불러왔습니다."
	historyNoReport    = "이 날짜에 저장한 일지가 없습니다."
)

// Report export and history recording. Files are published first and
// recorded in history afterwards, so a failed record is retried, never
// exported twice.
const (
	exportSaved          = "일지를 저장했습니다"
	exportAgainTitle     = "이미 저장한 일지입니다."
	exportAgainBody      = "한 번 더 저장하면 같은 날짜의 파일이 새 이름으로 하나 더 만들어집니다."
	exportAgainYes       = "새 파일로 한 번 더 저장"
	exportAgainNo        = "폴더 열기"
	exportAgainAsk       = "이미 저장한 일지입니다. 새 파일로 한 번 더 저장할까요?\n\n[예] 한 번 더 저장 · [아니요] 폴더 열기 · [취소] 닫기"
	exportHistoryPending = "파일은 저장했지만 이력에 기록하지 못했습니다. [이력 다시 기록]을 누르면 같은 파일을 이력에 기록합니다."
	exportHistoryRetry   = "이력 다시 기록"
	exportHistoryDone    = "저장한 일지를 이력에 기록했습니다."
	exportsRecovered     = "이전에 저장한 일지 %d건을 이력에 기록했습니다."
	exportsRecoverFailed = "이전에 저장한 일지를 이력에 기록하지 못했습니다. 다음 실행 때 다시 시도합니다."
	exportCleanupPending = "저장 확인 기록을 정리하지 못했습니다. 다음 실행 때 다시 정리합니다."
	exportUploaded       = "로컬 저장 및 S3 업로드 완료"
	exportUploadHeld     = "로컬 저장은 완료했지만 S3 업로드는 보류되었습니다."
)

// FriendlyErrorKO is friendlyErrorKO for callers outside the package.
func FriendlyErrorKO(context string, err error) string { return friendlyErrorKO(context, err) }

// friendlyErrorKO turns err into one or two short Korean sentences. context,
// when set, is a full sentence describing the failed action such as
// "템플릿을 검사하지 못했습니다." and is placed in front of the cause.
func friendlyErrorKO(context string, err error) string {
	if err == nil {
		return ""
	}
	var s *stepError
	if errors.As(err, &s) && context == "" {
		context = s.step
	}
	cause := explainKO(err)
	if cause == "" {
		if context != "" {
			return context + " 잠시 후 다시 시도해 주세요."
		}
		return fallbackKO
	}
	if context == "" || cause == context {
		return cause
	}
	return context + " " + cause
}

var (
	errnoInUse    = []syscall.Errno{32, 33}                              // sharing and lock violation
	errnoDiskFull = []syscall.Errno{39, 112}                             // handle disk full, disk full
	errnoBadName  = []syscall.Errno{123, 161, 206, 267}                  // invalid name, bad path, too long, not a directory
	errnoNotReady = []syscall.Errno{15, 21, 53, 64, 67, 121, 1231, 1232} // drive, network path or share unavailable
)

// explainKO returns the Korean cause of err, or "" when unknown.
func explainKO(err error) string {
	var k koError
	if errors.As(err, &k) {
		return string(k)
	}
	const flowSetup = "설정의 연동 탭에서 플로우 주소와 개인 키를 확인해 주세요."
	const flowAuth = "Flow API 키 인증에 실패했습니다. 설정에서 개인 API 키를 확인해 주세요."
	const flowForbidden = "현재 Flow 요금제 또는 API 키 권한으로 사용할 수 없는 기능입니다."
	const flowLimit = "Flow API 요청 한도를 초과했습니다. 잠시 후 다시 시도해 주세요."
	switch {
	case errors.Is(err, flow.ErrRateLimited):
		return flowLimit
	case errors.Is(err, flow.ErrForbidden):
		return flowForbidden
	case errors.Is(err, flow.ErrUnauthorized):
		return flowAuth
	}
	const tooLarge = "S3에는 50메비바이트 이하의 파일만 저장할 수 있습니다."
	const badKey = "S3 키를 확인해 주세요. 빈 경로, 점으로 시작하는 이름, 역슬래시, 콜론은 사용할 수 없습니다."
	if errors.Is(err, syncengine.ErrFlowNotConfigured) {
		return flowSetup
	}
	var pb *pbclient.APIError
	if errors.As(err, &pb) {
		code, _ := pb.Data["code"].(string)
		upstream, _ := pb.Data["flowCode"].(string)
		switch {
		case code == "FORBIDDEN_ERROR" || upstream == "FORBIDDEN_ERROR" || code == "flow_auth_failed" && fmt.Sprint(pb.Data["upstreamStatus"]) == "403":
			return flowForbidden
		case code == "flow_auth_failed" || upstream == "UNAUTHORIZED_ERROR" || code == "UNAUTHORIZED_ERROR":
			return flowAuth
		case code == "flow_rate_limited" || pb.Status == 429 && strings.Contains(pb.Path, "/flow/"):
			return flowLimit
		case code == "shw_keys_encryption_required":
			return "서버에 API 키 암호화가 설정되지 않아 키를 서버에 저장하지 않았습니다. 서버 관리자에게 암호화 키 설정을 요청해 주세요."
		case code == "flow_not_found":
			// Upstream Flow 404, not a missing PocketBase route.
			return "요청한 Flow 채팅방 또는 일정을 찾을 수 없습니다."
		case (pb.Status == 503 || pb.Status == 412) && (strings.Contains(pb.Path, "/flow/") || strings.HasPrefix(code, "flow_")):
			return flowSetup
		case pb.Status == 412 && strings.Contains(pb.Path, "/s3/"):
			return "S3 버킷이 없습니다. 저장소 관리 콘솔에서 버킷을 먼저 만들어 주세요."
		case pb.Status == 409 && strings.Contains(pb.Path, "/s3/"):
			return "같은 키에 등록되지 않은 파일이 있습니다. 다른 S3 키를 사용해 주세요."
		case pb.Status == 409 && strings.Contains(pb.Path, "/watchers/"):
			return "이미 게시판을 확인 중입니다. 잠시 후 다시 시도해 주세요."
		case pb.Status == 409 && strings.Contains(pb.Path, "/signals/"):
			return "이미 처리된 알림의 상태를 바꿀 수 없습니다. 목록을 새로고침해 주세요."
		case pb.Status == 413 && strings.Contains(pb.Path, "/s3/"):
			return tooLarge
		case pb.Status == 400 && strings.Contains(pb.Path, "/s3/"):
			return badKey
		}
		switch pb.Status {
		case 400:
			if pb.Path == "" || strings.HasSuffix(pb.Path, "/auth-with-password") {
				return "이메일 또는 비밀번호가 올바르지 않습니다."
			}
			return "서버가 요청을 처리할 수 없습니다. 입력한 내용을 확인해 주세요."
		case 401:
			return "로그인이 만료되었습니다. 다시 로그인해 주세요."
		case 403:
			return "이 계정에는 해당 작업을 수행할 권한이 없습니다."
		case 404:
			return "동기화 서비스를 찾을 수 없습니다. 서버 주소와 서버 설정을 확인해 주세요."
		case 413:
			return "전송할 데이터가 너무 큽니다. 파일 크기를 확인해 주세요."
		case 429:
			return "요청이 너무 많습니다. 잠시 후 다시 시도해 주세요."
		case 502, 503:
			return "서버가 재시작 중이거나 일시적으로 응답하지 않습니다. 잠시 후 다시 시도해 주세요."
		case 408, 504, 524:
			return "서버 응답 시간이 초과되었습니다. 잠시 후 다시 시도해 주세요."
		default:
			return "동기화 서버에서 요청을 처리하지 못했습니다. 잠시 후 다시 시도해 주세요."
		}
	}
	msg := err.Error()
	low := strings.ToLower(msg)

	switch {
	case containsAny(low, "50 mib", "52428800"):
		return tooLarge
	case containsAny(low, "invalid s3 object key", "invalid managed file destination", "invalid archive destination"):
		return badKey
	case strings.Contains(low, "invalid bucket name"):
		return "S3 버킷 이름을 확인해 주세요."
	case containsAny(low, "s3 upload receipt", "s3 checksum", "archive checksum", "managed file sha-256"):
		return "파일 검증에 실패했습니다. 원본을 확인한 뒤 다시 전송해 주세요."
	case strings.Contains(low, "managed file revision"):
		return "파일 정보가 변경되었습니다. 목록에서 다시 선택해 주세요."
	case strings.Contains(low, "missing managed file path"):
		return "업로드할 로컬 파일을 선택해 주세요."
	case strings.Contains(low, "watcher run"):
		return "일부 게시판을 확인하지 못했습니다. 활동 로그를 확인해 주세요."
	case containsAny(low, "invalid signal", "invalid ack"):
		return "알림 정보를 확인할 수 없습니다. 목록을 새로고침해 주세요."
	case containsAny(low, "flow http 503", "flow http 412", "flow requires", "missing flow api", "missing flow credentials"):
		return flowSetup
	case containsAny(low, "flow http 401", "flow_auth_failed", "unauthorized_error"):
		return flowAuth
	case containsAny(low, "flow http 403", "forbidden_error"):
		return flowForbidden
	case containsAny(low, "flow http 429", "flow_rate_limited"):
		return flowLimit
	case strings.Contains(low, "flow sync incomplete"):
		return "Flow 동기화가 일부 완료되지 않았습니다. 잠시 후 다시 시도해 주세요."
	case strings.Contains(low, "flow chat"):
		return "채팅방과 메시지 길이를 확인해 주세요."
	case strings.Contains(low, "flow event"):
		return "일정의 제목과 내용, 날짜 및 시간을 확인해 주세요."
	case containsAny(low, "flow project", "flow title", "flow body", "flow publish fields"):
		return "게시할 프로젝트와 제목, 본문 길이를 확인해 주세요."
	case containsAny(low, "flow http", "flow network", "invalid flow", "missing flow"):
		return "플로우 요청에 실패했습니다. 연동 주소와 연결 상태를 확인해 주세요."
	case errors.Is(err, domain.ErrPocketBaseHTTPS):
		return "보안을 위해 외부 PocketBase 서버는 https:// 주소만 사용할 수 있습니다."
	case errors.Is(err, syncengine.ErrTemplateTooLarge):
		return "템플릿 파일은 20메비바이트 이하만 사용할 수 있습니다."
	case errors.Is(err, syncengine.ErrPayloadTooLarge):
		return "동기화할 항목이 2 MiB를 초과했습니다. 내용을 줄인 뒤 다시 저장해 주세요."
	case errors.Is(err, syncengine.ErrAuthNeeded), errors.Is(err, syncengine.ErrUnauthorized), errors.Is(err, pbclient.ErrNotAuthenticated):
		return "로그인이 만료되었거나 필요합니다. 동기화 설정에서 다시 로그인해 주세요."
	case errors.Is(err, syncengine.ErrConflict):
		return "다른 기기에서 같은 내용을 변경했습니다. 잠시 후 다시 동기화해 주세요."
	case errors.Is(err, sqlite.ErrAccountMismatch):
		return "이 PC의 데이터에 연결된 서버와 계정으로 로그인해 주세요."
	case errors.Is(err, dual.ErrBlocked):
		return "비공개 메모 내용이 회사 보고서에 포함되어 저장이 차단되었습니다. 검토 후 수정해 주세요."
	case errors.Is(err, context.Canceled):
		return "작업이 취소되었습니다."
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "요청 시간이 초과되었습니다. 잠시 후 다시 시도해 주세요."
	case errors.Is(err, updater.ErrVersion):
		return "이미 최신 버전을 사용하고 있습니다."
	case errors.Is(err, updater.ErrSignature):
		return "업데이트 서명을 확인할 수 없어 설치를 중단했습니다."
	case errors.Is(err, updater.ErrChecksum):
		return "내려받은 업데이트 파일이 손상되어 설치를 중단했습니다."
	case errors.Is(err, updater.ErrArchive):
		return "업데이트 압축 파일의 구성이 올바르지 않습니다."
	case errors.Is(err, ai.ErrRefused):
		return "AI 서비스가 요청을 거절했습니다. 메모 내용을 확인한 뒤 다시 시도해 주세요."
	case errors.Is(err, ai.ErrNoClient):
		return "AI 공급사가 설정되지 않았습니다. 설정에서 API 키를 확인해 주세요."
	case errors.Is(err, xlsx.ErrExists), errors.Is(err, fs.ErrExist):
		return "같은 이름의 파일이 이미 있습니다. 잠시 후 다시 저장해 주세요."
	}

	var api *ai.APIError
	if errors.As(err, &api) {
		switch code := api.StatusCode; {
		case code == 401 || code == 403:
			return "API 인증에 실패했습니다. 설정에서 API 키를 확인해 주세요."
		case code == 429:
			return "API 요청 한도를 초과했습니다. 잠시 후 다시 시도해 주세요."
		case code == 404:
			return "AI 모델을 찾을 수 없습니다. 설정에서 공급사와 모델을 확인해 주세요."
		case code == 400 || code == 413 || code == 422:
			return "AI 서비스가 요청을 처리하지 못했습니다. 메모 내용을 줄인 뒤 다시 시도해 주세요."
		case code >= 500:
			return "AI 서비스에 일시적인 문제가 있습니다. 잠시 후 다시 시도해 주세요."
		case strings.Contains(strings.ToLower(api.Message), "incomplete"):
			return "AI 응답이 중간에 끊겼습니다. 다시 시도해 주세요."
		default:
			return "AI 응답을 받지 못했습니다. 잠시 후 다시 시도해 주세요."
		}
	}

	var path *fs.PathError
	if errors.As(err, &path) && strings.TrimSpace(path.Path) == "" {
		return "파일 경로를 먼저 선택해 주세요."
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch {
		case inErrno(errno, errnoInUse):
			return "파일이 다른 프로그램에서 열려 있습니다. 엑셀 등에서 파일을 닫은 뒤 다시 시도해 주세요."
		case inErrno(errno, errnoDiskFull):
			return "디스크 공간이 부족합니다. 공간을 확보한 뒤 다시 시도해 주세요."
		case inErrno(errno, errnoBadName):
			return "파일 또는 폴더 경로가 올바르지 않습니다. 경로를 다시 확인해 주세요."
		case inErrno(errno, errnoNotReady):
			return "드라이브 또는 네트워크 경로에 연결할 수 없습니다."
		}
	}
	switch {
	case errors.Is(err, fs.ErrNotExist), strings.Contains(low, "cannot find the file"), strings.Contains(low, "cannot find the path"):
		return "지정한 파일 또는 폴더를 찾을 수 없습니다."
	case errors.Is(err, fs.ErrPermission), strings.Contains(low, "access is denied"), strings.Contains(low, "readonly database"):
		return "파일 또는 폴더 접근 권한이 없습니다."
	}

	var certErr x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalidCert x509.CertificateInvalidError
	if errors.As(err, &certErr) || errors.As(err, &hostErr) || errors.As(err, &invalidCert) || strings.Contains(low, "x509:") || strings.Contains(low, "tls:") {
		return "보안 연결을 확인할 수 없습니다. 회사 네트워크 또는 프록시 설정을 확인해 주세요."
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "요청 시간이 초과되었습니다. 잠시 후 다시 시도해 주세요."
	}
	var dnsErr *net.DNSError
	var opErr *net.OpError
	if errors.As(err, &dnsErr) || errors.As(err, &opErr) || errors.As(err, &netErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		containsAny(low, "no such host", "connection refused", "connection reset", "network is unreachable", "network unreachable", "network offline", "release download failed", "unexpected eof") {
		return "네트워크 연결을 확인해 주세요."
	}

	// Package errors without exported sentinels, matched by their fixed text.
	switch {
	case containsAny(low, "invalid pocketbase url", "base url", "unsupported url scheme"):
		return "서버 주소를 확인해 주세요."
	case strings.Contains(low, "identity and password"):
		return "이메일과 비밀번호를 입력해 주세요."
	case strings.Contains(low, "template sha-256 mismatch"):
		return "내려받은 템플릿이 원본과 일치하지 않습니다. 다시 시도해 주세요."
	case containsAny(low, "invalid template extension", "template data is empty"):
		return "개인 문서 또는 회사 엑셀 템플릿의 형식과 내용을 확인해 주세요."
	case containsAny(low, "pbclient:", "invalid pull cursor", "incomplete full snapshot", "missing push acknowledgement", "invalid sync", "invalid remote conflict"):
		return "동기화 서버의 응답을 확인할 수 없습니다. 서버 설정을 확인해 주세요."
	case containsAny(low, "database is locked", "sqlite_busy", "database table is locked"):
		return "데이터 파일을 다른 작업에서 사용 중입니다. 잠시 후 다시 시도해 주세요."
	case containsAny(low, "file is not a database", "malformed", "invalid existing backup"):
		return "데이터 파일이 손상되었을 수 있습니다. 백업 폴더를 확인해 주세요."
	case containsAny(low, "disk is full", "sqlite_full"):
		return "디스크 공간이 부족합니다. 공간을 확보한 뒤 다시 시도해 주세요."
	case strings.Contains(low, "unsupported schema version"):
		return "이 버전에서 열 수 없는 데이터 파일입니다. 프로그램을 최신 버전으로 업데이트해 주세요."
	case strings.Contains(low, "invalid repository"):
		return "GitHub 저장소는 owner/repo 형식으로 입력해 주세요."
	case strings.Contains(low, "release asset unavailable"):
		return "새 버전 정보를 찾을 수 없습니다. 저장소 주소를 확인해 주세요."
	case strings.Contains(low, "incomplete release asset"):
		return "업데이트 파일을 끝까지 내려받지 못했습니다. 다시 시도해 주세요."
	case strings.Contains(low, "previous backup still exists"):
		return "이전 업데이트 정리가 끝나지 않았습니다. 프로그램을 다시 시작한 뒤 시도해 주세요."
	case strings.Contains(low, "before hire date"):
		return "작성일이 입사일보다 앞섭니다. 설정에서 입사일을 확인해 주세요."
	case strings.Contains(low, "output root directory is required"):
		return "보고서 폴더를 찾을 수 없습니다. 프로그램 폴더를 확인해 주세요."
	case strings.Contains(low, "company template is required"):
		return "회사 템플릿(.xlsx) 파일을 먼저 선택해 주세요."
	case strings.Contains(low, "personal markdown is empty"):
		return "개인 일지 내용이 비어 있습니다."
	case strings.Contains(low, "path pattern"):
		return "보고서 파일 이름을 만들 수 없습니다. 작성자 이름을 확인해 주세요."
	case strings.Contains(low, "no free file name"):
		return "같은 이름의 파일이 너무 많아 저장할 이름을 정하지 못했습니다."
	case strings.Contains(low, "report sheet") && strings.Contains(low, "not found"), strings.Contains(low, "not found in workbook"):
		return "템플릿에서 보고서 시트를 찾을 수 없습니다. 회사 템플릿을 확인해 주세요."
	case strings.Contains(low, "xlsx: mapping"):
		return "템플릿 칸 설정이 올바르지 않습니다. 회사 템플릿을 확인해 주세요."
	case strings.Contains(low, "reopen validation"), strings.Contains(low, "stage 1"), strings.Contains(low, "stage-1"):
		return "저장한 엑셀 파일 검증에 실패해 저장을 취소했습니다. 회사 템플릿을 확인해 주세요."
	case containsAny(low, "zip:", "not a valid zip", "workbook.xml", "unsupported workbook", "template zip", "workbook rels", "sharedstrings", "relationship"):
		return "올바른 엑셀(.xlsx) 파일이 아닙니다. 회사 템플릿 파일을 확인해 주세요."
	case containsAny(low, "password", "encrypted"):
		return "암호가 걸린 엑셀 파일은 사용할 수 없습니다."
	case containsAny(low, "not valid json", "decode response", "decode company", "decode personal", "journal is empty", "no candidates", "no choices"):
		return "AI 응답을 해석하지 못했습니다. 다시 시도하거나 오프라인 초안을 사용해 주세요."
	case strings.Contains(low, "model is required"):
		return "AI 모델 설정을 확인해 주세요."
	case strings.Contains(low, "invalid credential size"), strings.Contains(low, "cryptunprotect"):
		return "저장된 API 키를 읽을 수 없습니다. 설정에서 키를 다시 입력해 주세요."
	case strings.Contains(low, "invalid recurrence"):
		return "매주 반복은 요일을 하나 이상 선택해 주세요."
	case strings.Contains(low, "expected hh:mm"), strings.Contains(low, "invalid work times"):
		return "시간은 HH:MM 형식으로 입력해 주세요."
	case strings.Contains(low, "provide a title and a due time"):
		return "업무 제목과 접수 시각 이후의 기한을 입력해 주세요."
	case strings.Contains(low, "unknown time zone"):
		return "시간대 설정을 확인해 주세요."
	}

	var numErr *strconv.NumError
	if errors.As(err, &numErr) {
		return "숫자 형식이 올바르지 않습니다."
	}
	var timeErr *time.ParseError
	if errors.As(err, &timeErr) {
		return "날짜 또는 시간 형식이 올바르지 않습니다."
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return "데이터 형식이 올바르지 않습니다."
	}
	// A plain Korean sentence written elsewhere in this program.
	if hasHangul(msg) && !strings.Contains(msg, ": ") {
		return msg
	}
	return ""
}

func inErrno(e syscall.Errno, list []syscall.Errno) bool {
	for _, v := range list {
		if e == v {
			return true
		}
	}
	return false
}

func containsAny(s string, parts ...string) bool {
	for _, p := range parts {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func hasHangul(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

var (
	tableKO = map[string]string{"today": "오늘", "tomorrow": "내일", "issues": "이슈", "misc": "기타"}
	fieldKO = map[string]string{"task": "업무 내용", "category": "업무 구분", "project": "프로젝트", "column_d": "시간대/상태", "note": "비고"}
	fieldRe = regexp.MustCompile(`^([a-z]+)\[(\d+)\](?:\.([a-z_]+))?$`)
	quoted  = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
	cellRe  = regexp.MustCompile(`\b([A-Z]{1,3}[0-9]{1,7})\b`)
)

// fieldLabelKO turns "today[0].task" into "오늘 1행 업무 내용".
func fieldLabelKO(f string) string {
	if m := fieldRe.FindStringSubmatch(f); m != nil {
		n, _ := strconv.Atoi(m[2])
		label := tableKO[m[1]] + " " + strconv.Itoa(n+1) + "행"
		if name, ok := fieldKO[m[3]]; ok {
			label += " " + name
		}
		return label
	}
	if t, ok := tableKO[f]; ok {
		return t
	}
	switch f {
	case "overtime":
		return "초과 근무"
	case "dayNumber":
		return "근무 일수"
	case "carry":
		return "전날 계획"
	}
	return ""
}

func quotes(s string) []string {
	var out []string
	for _, m := range quoted.FindAllStringSubmatch(s, -1) {
		v, err := strconv.Unquote(`"` + m[1] + `"`)
		if err != nil {
			v = m[1]
		}
		out = append(out, v)
	}
	return out
}

func nth(v []string, i int) string {
	if i < len(v) {
		return v[i]
	}
	return ""
}

var severityKO = map[string]string{dual.SeverityBlock: "차단", dual.SeverityWarn: "경고", dual.SeverityInfo: "참고"}

// warningKO renders a review warning as one Korean line.
func warningKO(w dual.Warning) string {
	return "[" + severityKO[w.Severity] + "] " + warningTextKO(w)
}

// warningTextKO is warningKO without the severity, for the review list,
// which shows the severity in its own column.
func warningTextKO(w dual.Warning) string {
	q := quotes(w.Message)
	where := fieldLabelKO(w.Field)
	at := ""
	if where != "" {
		at = where + ": "
	}
	var text string
	switch w.Code {
	case "decision_completion", "decision_missing", "decision_unavailable":
		return w.Message
	case "privacy_leak":
		text = fmt.Sprintf("개인 메모로 보이는 표현 ‘%s’이(가) 회사 보고서에 있습니다.", nth(q, 0))
	case "enum_normalized":
		text = fmt.Sprintf("‘%s’을(를) 템플릿 목록 값 ‘%s’(으)로 맞췄습니다.", nth(q, 0), nth(q, 1))
	case "enum_mismatch":
		text = fmt.Sprintf("‘%s’은(는) 템플릿 드롭다운에 없는 값이라 비웠습니다.", nth(q, 0))
	case "slot_overflow":
		text = "템플릿 행 수를 넘었습니다. 초과한 행은 저장할 때 제외됩니다."
	case "carry_unverified":
		text = fmt.Sprintf("‘%s’은(는) 어제 계획과 같지만 오늘 메모에 완료 근거가 없습니다.", nth(q, 0))
	case "carry_unresolved":
		text = fmt.Sprintf("어제 계획한 ‘%s’이(가) 오늘 보고서에 없습니다. 완료했는지 확인해 주세요.", nth(q, 0))
	case "previous_missing":
		f := strings.Fields(w.Message)
		if from := f[len(f)-1]; from != "-" {
			text = fmt.Sprintf("%s 일지 파일이 이 PC에 없어 %s 일지에서 이어 썼습니다. 그날 일지를 먼저 저장하면 더 정확합니다.", nth(f, 1), from)
		} else {
			text = fmt.Sprintf("%s 일지 파일이 이 PC에 없어 이전 업무를 이어 쓰지 못했습니다.", nth(f, 1))
		}
	case "carry_restored":
		n, _, _ := strings.Cut(w.Message, " ")
		text = fmt.Sprintf("초안에서 빠진 이전 일지 업무 %s건을 다시 넣었습니다. 끝난 업무면 지워 주세요.", n)
	case "template_drift":
		text = driftKO(w.Message)
	case "no_template":
		text = "회사 템플릿이 없어 드롭다운 값을 확인하지 못했습니다."
	case "no_previous_journal":
		text = "이전 일지를 찾지 못해 새 기록으로 시작합니다."
	case "offline":
		text = "AI 공급사가 설정되지 않아 오프라인 초안을 만들었습니다."
	case "ai_personal_failed":
		text = "AI 개인 일지 작성에 실패해 오프라인 초안을 사용했습니다."
	case "ai_company_failed":
		text = "AI 회사 보고서 작성에 실패해 오프라인 초안을 사용했습니다."
	case "overtime_mismatch":
		text = "초과 근무 기록이 맞지 않아 7번 항목을 자동 계산 값으로 바꿨습니다."
	case "day_number_mismatch", "day_number_missing":
		text = "일지에 적힌 근무 일수가 계산 값과 다릅니다. 확인해 주세요."
	default:
		text = "확인이 필요한 항목이 있습니다."
	}
	return at + text
}

// xlsxWarningKO renders a post-save workbook warning in Korean.
func xlsxWarningKO(w xlsx.Warning) string {
	table := tableKO[w.Table]
	switch w.Code {
	case "slot_overflow":
		return fmt.Sprintf("[경고] %s 표의 행이 템플릿보다 많아 일부 행을 제외했습니다.", table)
	case "formula_protected":
		return fmt.Sprintf("[참고] 수식이 있는 셀(%s)은 그대로 두었습니다.", w.Cell)
	case "empty_task":
		return fmt.Sprintf("[참고] %s 표에 업무 내용이 빈 행이 있습니다(%s).", table, w.Cell)
	}
	return "[참고] 저장한 엑셀 파일에 확인할 항목이 있습니다."
}

var lookupKO = map[string]string{
	ai.EnumCategory: "업무 구분",
	ai.EnumProject:  "프로젝트",
	ai.EnumColumnD:  "D열(시간대/상태)",
	ai.EnumStaff:    "작성자",
	"time_of_day":   "시간대",
	"status":        "진행 상태",
	"work_type":     "근무 형태",
}

// templateSummaryKO describes an inspected company template, e.g.
// "템플릿 정상 · 시트 '일일보고' · 오늘/내일/이슈 8 / 5 / 4칸 · 기타 A32:E32 · ...".
func templateSummaryKO(info *xlsx.TemplateInfo) string {
	m := info.Mapping
	parts := []string{
		fmt.Sprintf("시트 '%s'", m.Sheet),
		fmt.Sprintf("오늘/내일/이슈 %d / %d / %d칸", m.Capacity(xlsx.TableToday), m.Capacity(xlsx.TableTomorrow), m.Capacity(xlsx.TableIssues)),
	}
	if r := info.MiscRange(); r != "" {
		parts = append(parts, "기타 "+r)
	}
	var head []string
	for _, c := range []struct{ cell, name string }{{m.DateCell, "날짜"}, {m.AuthorCell, "작성자"}} {
		if c.cell != "" {
			head = append(head, c.name+" "+strings.ToUpper(c.cell))
		}
	}
	if len(head) > 0 {
		parts = append(parts, strings.Join(head, ", "))
	}
	if n := len(info.Enums[xlsx.FieldProject]); n > 0 {
		parts = append(parts, fmt.Sprintf("프로젝트 목록 %d개", n))
	}
	parts = append(parts, fmt.Sprintf("드롭다운 %d개", len(info.Validations)))
	summary := strings.Join(parts, " · ")
	if len(info.Drift) > 0 {
		return fmt.Sprintf("템플릿 확인 필요 %d건 · %s · %s", len(info.Drift), driftKO(info.Drift[0]), summary)
	}
	return "템플릿 정상 · " + summary
}

// driftKO translates a template inspection note.
func driftKO(s string) string {
	q := quotes(s)
	cells := cellRe.FindAllString(s, -1)
	cell := nth(cells, 0)
	switch {
	case strings.HasPrefix(s, "protected cell"):
		return fmt.Sprintf("보호할 셀(%s)에 템플릿 수식이 없습니다.", cell)
	case strings.HasPrefix(s, "writable slot"):
		return fmt.Sprintf("입력 칸(%s)에 수식이 있어 값을 쓰지 않습니다.", cell)
	case strings.HasPrefix(s, "dateCell"):
		return fmt.Sprintf("날짜 셀(%s)이 병합 영역의 첫 칸이 아닙니다.", cell)
	case strings.HasPrefix(s, "misc cell"):
		return fmt.Sprintf("기타 셀(%s)이 병합 영역의 첫 칸이 아닙니다.", cell)
	case strings.HasPrefix(s, "lookup sheet"):
		return fmt.Sprintf("목록 시트(%s)를 찾을 수 없습니다.", nth(q, 0))
	case strings.HasPrefix(s, "lookup "):
		key, _, _ := strings.Cut(strings.TrimPrefix(s, "lookup "), ":")
		if name, ok := lookupKO[key]; ok {
			return fmt.Sprintf("목록 시트에서 %s 값을 읽지 못했습니다.", name)
		}
		return "목록 시트의 값을 읽지 못했습니다."
	case strings.HasPrefix(s, "validation list for"):
		return fmt.Sprintf("드롭다운 목록(%s)이 목록 시트와 다릅니다.", cell)
	case strings.HasPrefix(s, "validation "):
		return "데이터 유효성 목록을 읽지 못했습니다."
	case strings.HasPrefix(s, "no dropdown validation"):
		return fmt.Sprintf("드롭다운이 없는 칸(%s)은 목록 시트 값을 사용합니다.", cell)
	}
	return "템플릿 구조가 예상과 다릅니다."
}

// sourceKO names where a draft came from.
func sourceKO(s string) string {
	if s == "ai" {
		return "AI"
	}
	return "오프라인"
}

// levelKO translates a reasoning level such as "medium".
func levelKO(level string) string {
	switch strings.ToLower(level) {
	case "minimal", "low":
		return "낮음"
	case "medium":
		return "보통"
	case "high":
		return "높음"
	}
	return level
}
