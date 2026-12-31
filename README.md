# SinsulHardWorker

A Windows x64 journal and silent reminder app built with Windigo and SQLite. The resizable main window opens at 1420 × 800 DIP, limited by the available screen area.

## First run

1. In 설정 → AI, choose OpenAI or Gemini, enter the matching API key and save. Until the selected provider has a saved key, only settings are available. All work screens and reminders, including Flow notifications, stay disabled. The app checks for a local key without contacting the provider.
2. PocketBase is optional. Sign in under 설정 → 동기화 to restore saved keys and sync records automatically. You can sign in before entering a key.
3. Choose the company workbook under 설정 → 템플릿. In 업무 일지, type a free-form memo. The app autosaves the memo after one second. Press Ctrl+Enter in the memo to create and save both the personal journal and company workbook. 미리보기 opens an editable draft without writing files.

## Reminders

Use 반복 알림 for daily or weekly reminders, or 일회성 알림 for a particular date and time. The popup closes after 15 seconds, or sooner with ×. It never marks a task complete or inserts a journal entry. A configured pre-alert does not replace the actual due-time reminder. Server notifications can still request an explicit response.

In Flow 캘린더, select an event and click 회의록 알림 설정. Keep only the recurring part of the title, choose a delay from the scheduled end (default zero), and save. You can also set this up directly in 회의록 알림. This PC stores one rule locally. Matching ignores whitespace and letter case and excludes all-day events. The app checks the latest end time while running, including in the tray. It does not write meeting minutes or send mail. Leave the app running and connected. After a lock, presentation, restart or disconnection, it can catch up on the last 12 hours. The server cache can delay detection of new or earlier meetings. A stale or failed refresh defers delivery until a successful check.

## Portable installation

Download `sinsulhardworker-windows-amd64.zip` from Releases. Extract the whole archive into a writable folder on your computer or USB drive. It contains only `sinsulhardworker.exe` and an empty `data\` directory. Run the executable from there. Close the app before moving or backing up the entire folder. Windows DPAPI credentials are tied to your Windows account and machine, so you may need to sign in again on another PC.

The app keeps its files under `<exe_dir>\data\`, including dependency temporary files. Normal use requires no installer, profile folders or registry changes. Windows login startup is an explicit opt-in. Windows itself and other applications that open reports may keep their own history.

| Path under `data\` | Contents |
| --- | --- |
| `work.db` | SQLite database and local settings |
| `backups\` | Daily snapshots retained for seven days |
| `templates\` | Imported Markdown and Excel templates |
| `managed\`, `attachments\` | Managed files and saved attachments |
| `downloads\` | Copies downloaded from 클라우드 |
| `reports\` | `개인일지\` for journals, `회사보고서\` for company workbooks, app records in `.shw-records\` and `.shw-pending\` |
| `tmp\` | Process-local TEMP and TMP, including `excelize\` and `updates\` |
| `logs\` | Diagnostic logs |

## Build

Install Go 1.27.5 or later. From PowerShell at the repository root run

```powershell
$env:CGO_ENABLED = '0'
go test -count=1 ./...
go vet ./...
go generate ./cmd/sinsulhardworker
go build -trimpath -ldflags="-s -w -H=windowsgui -X main.version=v0.4.7" -o dist/sinsulhardworker.exe ./cmd/sinsulhardworker
node --test server/pocketbase/test/*.test.mjs
```

The CI workflow runs only when started manually. Release tags build only after the Windows `go test` and `go vet` job and the PocketBase hook tests pass.

On Linux run the same tests and generation with `CGO_ENABLED=0` exported. Set `GOOS=windows GOARCH=amd64` for the cross-build. Generation runs pinned go-winres and places the ignored resource object beside the main package.

## Startup and storage

The tray icon and minimize-to-tray behavior are always on, even if you disabled them in an earlier version. A normal launch opens the main window. Minimizing hides it in the tray. Closing exits the app unless you enable "닫을 때 트레이로 보내기" under 설정 → 일반. Click the tray icon to restore the window. Right-click and choose 종료 to exit.

Login startup is off by default. Turn on 설정 → 일반 → "Windows 시작 시 트레이로 자동 실행" or run `--startup on` to write `"<path to exe>" --tray` to the current user's Run key. Run `--startup off` to remove it. A login launch starts silently in the tray. An enabled entry from an earlier version gains `--tray` on the next launch unless Windows Startup Apps has disabled it.

To bring an existing database forward, close the old app and copy its data folder into the portable `data\` folder before the first launch. Back up both folders first. The app upgrades an existing `data\work.db` through schema v4 in place. It never searches AppData for older databases.

- `--data-dir <path>` runs an isolated instance with its own database, with external service calls, startup changes and updates disabled.
- `--smoke-test` disables PocketBase and uses a temporary database under `data\tmp\` unless you specify `--data-dir`.
- `--test-alarm` uses a temporary database under `data\tmp\`, starts hidden and schedules an alarm eight seconds later.
- `--one-off "Task" --received 09:00 --due 15:00` creates work for today. Both times accept shorthand such as `9`, `930`, `9:5`, `14.30` or `"9시 30분"`. Omit `--received` to use the current local time.
- `--template input.xlsx --sheet Sheet1 --output daily.xlsx` creates `data\reports\daily.xlsx`. The optional output argument accepts only a single .xlsx filename and defaults to `daily.xlsx`. Existing files are preserved.

## PocketBase sync

Under 설정 → 동기화, check the server address and choose 로그인 및 동기화. An empty database restores the server snapshot. Existing records sync through a persistent queue. If an older session has background sync disabled, choose 자동 동기화 시작. Log out to keep further changes local. The database stays bound to its original server and user.

Use a server you trust with work records, templates and API keys. While signed in, the app uploads saved changes to templates and personal OpenAI, Gemini and Flow keys. The server needs `SHW_KEYS_ENC_KEY` to accept keys. Windows DPAPI protects the local session token and API keys. The app discards the password. Blank key fields preserve saved values. To remove a key, select 지우기 and save.

**서버에서 전체 복구 replaces local records, including pending edits, with current server records.** This is separate from downloading a database backup. See [server setup](server/pocketbase/README.md) for deployment details.

## Cloud archive

- In 설정 → 동기화, 일지 저장 시 S3에 업로드 is on by default. When signed in, saving a report uploads both the personal journal and company workbook. Create the bucket in the storage console first. DB 백업 업로드 is manual and excludes saved credentials.
- In 연동 · 파일 → 클라우드, choose 일지 to browse your S3 exports by work month or DB 백업 to list PocketBase snapshots. This view is read-only. 다운로드 verifies the size and checksum, then saves a new copy in `data\downloads\`. It preserves existing files and the active database.

## Notifications and Flow

Open 연동 · 파일 → 받은 알림 to see server notices, board alerts and Flow items. Use 게시판 확인 to run configured watchers, 첨부 저장 to save attachments or AI 초안 to draft from your memo. Flow 게시 asks for confirmation before publishing. Refresh 활동 로그 for recent server activity.

Choose PocketBase, direct access or disabled mode in 설정 → 연동. Flow 캘린더 shows a month grid in Korean time. Click a day to view its agenda, or use the arrow keys, Home and Page Up/Down. Use 지금 동기화 to update the PocketBase cache or fetch directly from the Flow Open API. 새로고침 reads the current cache in server mode. You can add an event to today’s journal, create an event, send a chat message or confirm a project post from the Flow tabs.

## Daily reports

The default company template mapping expects the 일일업무보고 sheet, with rows 6–13 for today, 16–20 for tomorrow, 23–26 for issues, and A29 for miscellaneous notes. Use 검사 in 설정 → 템플릿 to check dropdowns and layout. The personal Markdown template is optional.

Choose 최근 일지 to return to the current draft or saved pair. If the company template is missing, choose it in 설정 → 템플릿 first. Privacy findings, missing company entries or excess rows need review. Saving writes the journal to `data\reports\개인일지\YYYY-MM\` and the workbook to `data\reports\회사보고서\YYYY-MM\`. A JSON sidecar that pairs them goes to `data\reports\.shw-records\YYYY-MM\`. The journal is `{yyyy-mm-dd}.md`. The workbook is `일일업무보고_{author}_{yymmdd}.xlsx`, or `일일업무보고_{yymmdd}.xlsx` when the sanitized author name is empty. Workbooks saved as `{author}_{yymmdd}.xlsx` by v0.3.7 to v0.4.6 keep their names and still open. The JSON sidecar uses the same base name as the workbook. Existing reports receive a shared collision suffix. History previews the journal and links to both folders.

Until v0.4.4 both files shared one folder. The app moves recorded files to the new folders at startup and keeps history linked. A file that is open in another program stays in its old folder, still works, and moves at a later start. Files the app did not record are never moved.

### Earlier journals and carried work

To change a saved report, press 저장본 수정 on the 업무 일지 page or 보고서 수정 in 일지 보관함. The company report is read back from its `.xlsx`, so edits made in Excel are included. Saving writes a new numbered pair of files and never overwrites the earlier ones.

In 일지 보관함 choose 지난 일지 가져오기 and pick a ZIP of journals or one Markdown file. Files must be named `YYYY-MM-DD.md`; folders inside the ZIP do not matter. They are copied to `data\reports\개인일지\YYYY-MM\`, added to the history and, when 일지 저장 시 S3에 업로드 is on and you are signed in, uploaded to your cloud archive. A date that already has a different journal is skipped, never overwritten. Import the same file again to resume an interrupted upload.

Signing in on another PC, or 서버에서 전체 복구, also brings back saved journals and workbooks. The app reconnects files already in `data\reports\` and downloads the rest from your cloud archive to the same two folders, checking each checksum and never overwriting a local file. Only reports that were uploaded can be downloaded.

In 업무 일지, type a date beside 오늘 and press Enter to write or rewrite the journal of an earlier day. If the day already has one, 작성된 일지 보기 switches between it and the memo.

A new draft starts from the journal with the latest work date before its own, whether the app wrote it or you did. Unfinished `- [ ]` items under headings containing 진행 중, 예정/내일/이번 주/다음 주, 대기, 장기 or 반복 carry over with their details. If an AI draft leaves one out, the app puts it back and lists this in the review. Items finished today or marked `[O]` stop carrying over. Section 7 keeps its overtime rows, running total and free-form leave notes.

### AI and privacy

The selected provider uses a fixed model with medium reasoning effort. OpenAI uses GPT-6.1 Terra (`gpt-6.1-terra`) and Gemini uses Helium (`gemini-helium`). Preview and quick save send filtered notes and previous journal text to that provider for the personal draft. The company draft uses filtered work data, carry candidates and template rules. If generation fails, the app can fall back to a local draft.

To keep material out of journal-generation requests, prefix a line with `~`, `[개인]` or `#private` (`[개인]` also works after other labels, as in `**[대기][개인]**`), tag it with `#private` or `#개인`, or enclose it between `---private---` and `---end---`. The app restores withheld notes and work items locally under 개인 메모 (AI 미전송). High-severity privacy findings block export. **S3 uploads include the private notes in the saved personal journal.**

With Gemini selected, [Gemini Decision 2](https://ai.google.dev/gemini-api/docs/decisions) can make one extra check against filtered notes and work items. It sees company draft content only after privacy checks and receives no personal draft or previous journal. A probability of at least 95% for an unsupported completion claim or missing follow-up pauses quick save for review. The check never edits the draft. If it fails or times out after five seconds, saving can proceed.

## Updates and verification

New installations check `taeged-sinsul/sinsulhardworker` for updates by default. Signed updates require a trusted base64 Ed25519 public key embedded at build time with `-X main.updatePublicKey=...`. The release workflow reads the repository variable `RELEASE_SIGNING_PUBLIC_KEY` and signs with the matching secret `RELEASE_SIGNING_PRIVATE_KEY`. Builds without a public key cannot install updates.

Each release publishes the ZIP, `SHA256SUMS` for the ZIP, `manifest.json` and its detached Ed25519 signature `manifest.json.sig`. The updater checks the signature before reading the version, asset name, ZIP SHA-256 and executable SHA-256. It accepts only newer versions, verifies the download before opening it, and extracts only the verified executable. Staging and rollback files stay under `data\tmp\updates\`. The updater replaces only the EXE, restores it on a failed launch, and removes the backup after successful initialization. Your existing data survives the update.

### Pre-release checklist

1. Install Go 1.27.5 or later and Node.js 22. From the repository root run `powershell.exe -NoProfile -File scripts/check.ps1`. If Go or Node.js is absent from PATH, pass the executable paths with `-Go` and `-Node`. The script runs uncached Windows Go tests and vet with CGO disabled, Linux vet, build and test compilation, then the PocketBase hook tests. Fix any failure before proceeding.
2. Generate resources and build the Windows executable using the commands above with the intended version. Run the desktop checks below.
3. Verify the release signing key configuration and version. Run CI manually if desired. Push a `v*` tag only when ready to release. The release workflow repeats the Windows and hook checks before building.

Run these checks on an interactive desktop. Leave the foreground window unchanged while alarms appear.

```powershell
powershell.exe -NoProfile -File scripts/smoke.ps1
$env:SHW_TEST_EXE = (Resolve-Path dist/sinsulhardworker.exe).Path
go test -count=1 -v ./internal/ui
```

The smoke script checks manual dismissal and timeout by default. Pass `-Action Timeout` to run one case. The optional desktop test drives the native controls using a temporary database and synthetic workbook.
