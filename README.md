# SinsulHardWorker

A Windows x64 journal and silent reminder app built with Windigo and SQLite. The main window is 1180 × 740 DIP and can be maximized. The Today view autosaves free-form text after one second. Recurring rules and one-off tasks have separate editors. Leave a one-off alarm time blank to keep the task on the list without a popup.

## Portable installation

Download `sinsulhardworker-windows-amd64.zip` from Releases. Extract the whole archive into a writable folder on your computer or USB drive. It contains only `sinsulhardworker.exe` and an empty `data\` directory. Run the executable from there. Close the app before moving or backing up the entire folder. Windows DPAPI credentials are tied to your Windows account and machine, so you may need to sign in again on another PC.

The app keeps its files under `<exe_dir>\data\`, including dependency temporary files. Normal use requires no installer, profile folders or registry changes. Windows login startup is an explicit opt-in. Windows itself and other applications that open reports may keep their own history.

| Path under `data\` | Contents |
| --- | --- |
| `work.db` | SQLite database and local settings |
| `backups\` | Daily snapshots retained for seven days |
| `templates\` | Imported Markdown and Excel templates |
| `managed\`, `attachments\` | Managed downloads and saved attachments |
| `reports\` | Exports and recovery files in `.shw-pending\` |
| `tmp\` | Process-local TEMP and TMP, including `excelize\` and `updates\` |
| `logs\` | Diagnostic logs |

## Build

Install Go 1.27.5 or later. From PowerShell at the repository root run

```powershell
$env:CGO_ENABLED = '0'
go test -count=1 ./...
go vet ./...
go generate ./cmd/sinsulhardworker
go build -trimpath -ldflags="-s -w -H=windowsgui -X main.version=v0.3.8" -o dist/sinsulhardworker.exe ./cmd/sinsulhardworker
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

Open 설정 → 동기화, check the server address and sign in. Use a server you trust with your work records, templates and AI keys. The server must set `SHW_KEYS_ENC_KEY` to accept AI and Flow keys from the app. The app stores the session token with Windows DPAPI and discards the password. Each database stays bound to its original server and user after logout.

On sign-in, an empty database restores the server snapshot. Existing records sync through a persistent queue. Automatic sync is enabled by default. Save changes to the checkbox to pause or resume background sync. OpenAI, Gemini and personal Flow key changes saved while signed in are sent to the server even when automatic sync is paused.

Saving newly imported or modified templates while signed in uploads them automatically, even when background sync is paused. Database backup uploads remain manual. The backup excludes saved credentials. 서버에서 전체 복구 replaces local records, including pending edits, with the current server records. It does not download a database backup. See [server setup](server/pocketbase/README.md) for deployment details.

## Signals, files and Flow

Use 연동 · 파일 to refresh server signals, run configured watchers, save attachments or prepare an editable draft. AI 초안 작성 uses the selected provider when available and falls back to a local draft. Flow 게시 asks for confirmation before publishing the displayed text.

Choose PocketBase, direct access or disabled mode in 설정 → 연동. Flow → 캘린더 shows the selected month in Korean time. Use 지금 동기화 to update the PocketBase cache or fetch directly from the Flow Open API. 새로고침 reads the current cache in server mode. You can add an event to today’s journal, create an event, send a chat message or confirm a project post from the Flow tabs.

Windows DPAPI protects local API keys. PocketBase sign-in restores personal keys. The dots show the stored length and leave the edit buffer empty. Type a replacement or select 지우기 to stage a deletion, then choose 저장 to apply or 취소 to discard.

In 설정 → 동기화, automatic S3 archiving is on by default for signed-in users. It sends both the personal Markdown journal and company workbook to the configured bucket, independently of background record sync. Create the bucket in the storage console first. Managed file contents transfer separately through the download and upload buttons. Downloads always go into `data\managed\`, even when the original upload came from another folder. Local paths stay out of sync payloads. Refresh 활동 로그 to include recent server activity.

## Daily reports

Choose a company workbook in Settings → Templates. The default mapping expects the 일일업무보고 sheet, with rows 6–13 for today, 16–20 for tomorrow, 23–26 for issues, and A29 for miscellaneous notes. Use the template inspector to check dropdowns and layout. The personal Markdown template is optional. Saving a newly imported or modified template while signed in automatically uploads it to PocketBase, even with background sync paused.

Choose 일지 작성 to generate a new draft. Use 초안 계속 편집 to return to the current in-memory draft. Save writes the Markdown, workbook and JSON sidecar in `data\reports\{yymmdd}_업무일지\`. The journal is `{yyyy-mm-dd}.md`. The workbook is `{author}_{yymmdd}.xlsx`, or `일일업무보고_{yymmdd}.xlsx` when the sanitized author name is empty. The JSON sidecar uses the same base name as the workbook. Existing reports receive a shared collision suffix. History previews the journal and links to the export directory.

In Settings → AI, select OpenAI (GPT 6.1 Terra, medium) or Gemini (Gemini 4 Hydrogen, medium) and save. Windows DPAPI protects each provider's key separately. Blank key fields keep the saved keys. If the selected provider has a key, 일지 작성 automatically sends the personal notes and previous journal text to that provider for the personal draft, even if the model field was blank in an earlier version. Private lines are never sent: lines starting with `~`, `[개인]` or `#private`, lines tagged `#private` or `#개인`, lines between `---private---` and `---end---`, and private work items and item notes. The app adds them back to the draft under 개인 메모 (AI 미전송). Without a key for that provider, both drafts are generated offline. Check all company fields before saving. High-severity privacy findings block export.

## Updates and verification

New installations check `taeged-sinsul/sinsulhardworker` for updates by default. You can change the GitHub repository in settings. Signed updates require a trusted base64 Ed25519 public key embedded at build time with `-X main.updatePublicKey=...`. The release workflow reads the repository variable `RELEASE_SIGNING_PUBLIC_KEY` and signs with the matching secret `RELEASE_SIGNING_PRIVATE_KEY`. Builds without a public key cannot install updates.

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

The smoke script tests Done, 10m, 30m and Open by default. Pass `-Action Open` to run one case. The optional desktop test drives the native controls using a temporary database and synthetic workbook.
