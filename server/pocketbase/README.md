# SinsulHardWorker — PocketBase 서버 설정

SinsulHardWorker 데스크톱 앱의 다중 PC 동기화/백업, S3 보관함, 활동 로그, 감시(Watcher)·신호(Signal), Flow 연동용
PocketBase(v0.40.x) 스키마와 훅입니다.

이 디렉터리는 **URL·계정·키·회사/게시판/프로젝트 정보를 포함하지 않습니다.**
모든 비밀 값은 서버 환경 변수로, 감시 대상 URL·키워드·프로젝트 등은 PocketBase 컬렉션 데이터로만 설정하세요.
아래에서 `<pb-host>` 는 동기화 전용 PocketBase 인스턴스(예: `pb-2`)의 실제 호스트명으로 바꿔 읽으면 됩니다.

## 0. 배포 파일

| 파일 | 역할 |
| --- | --- |
| `pb_hooks/shw_schema.pb.js` | **웹 콘솔용 스키마 초기화 훅** — 서버 시작(`onBootstrap`) 시 + 수동 `POST /api/shw/admin/init-schema`(슈퍼유저) 로 아래 세 마이그레이션과 **완전히 동일한** `shw_*` 컬렉션 **21개** + `flow_api_key` 생성, `users.createRule = null` 잠금 (멱등) |
| `pb_migrations/1765900000_shw_init.js` | (SSH 설치용) 동기화용 `shw_*` 컬렉션 9개 생성 (멱등, down 지원) |
| `pb_migrations/1765910000_shw_phase3.js` | (SSH 설치용) 활동 로그·S3 인덱스·감시·관리 파일 컬렉션 6개 + `shw_user_keys.flow_api_key`(숨김) 추가 (멱등, down 지원) |
| `pb_migrations/1765920000_shw_flow_cache.js` | (SSH 설치용, v0.3.2) Flow 캐시 컬렉션 6개 (`shw_flow_*`) 생성 (멱등, down 지원) |
| `pb_hooks/shw_sync.pb.js` | `/api/shw/*` 동기화 API (bootstrap 의 Flow 키 하이드레이션 포함) + 스냅샷 보관 개수 정리 |
| `pb_hooks/shw_s3.pb.js` | S3 브리지(업로드/목록/다운로드) + 활동 로그 API |
| `pb_hooks/shw_watchers.pb.js` | 15분 주기 감시 cron + 신호(signal) API |
| `pb_hooks/shw_flow.pb.js` | Flow Open API v2.3.0 커넥터 + **24/7 캐시 cron 4개** (채팅/캘린더/프로젝트/정리) + 캐시 조회·일정 생성·채팅 전송·게시 API |

스키마는 **`shw_schema.pb.js` 훅(웹 콘솔, SSH 불필요)** 또는 **`pb_migrations/*.js` 3개(SSH)** 중 하나로 만듭니다.
둘 다 멱등이고 결과가 동일하므로 함께 있어도 안전합니다 (훅이 bootstrap 직후 먼저 만들고, 이후 `serve` 의 마이그레이션은 "이미 존재"로 건너뜀).

훅 파일 5개는 각각 **완전히 독립(self-contained)** 되어 있습니다. PocketBase JSVM은 라우트/cron/이벤트 핸들러마다
별도 VM 프로그램으로 실행하므로, 모든 헬퍼 함수가 핸들러 함수 안에 들어 있습니다.
따라서 관리자 UI의 **Functions** 워크벤치에서 파일 단위로 업로드/편집/활성화할 수 있습니다.

## 1. 설치 — 방법 A: 웹 콘솔만 사용 (SSH 불필요, 권장)

`pb_migrations/` 는 관리자 UI에서 올릴 수 없으므로, 스키마는 `shw_schema.pb.js` 훅이 대신 만듭니다.

1. `https://<pb-host>/_/` 에 슈퍼유저로 로그인 → **Functions** 워크벤치를 엽니다.
2. 아래 5개 파일을 **이 이름 그대로** 새 함수로 만들고(내용 붙여넣기) 저장·활성화합니다.
   `shw_schema.pb.js` 를 가장 먼저 추가하는 것을 권장합니다.

   | 순서 | 파일명 | 내용 |
   | --- | --- | --- |
   | 1 | `shw_schema.pb.js` | `pb_hooks/shw_schema.pb.js` 전체 |
   | 2 | `shw_sync.pb.js` | `pb_hooks/shw_sync.pb.js` 전체 |
   | 3 | `shw_s3.pb.js` | `pb_hooks/shw_s3.pb.js` 전체 |
   | 4 | `shw_watchers.pb.js` | `pb_hooks/shw_watchers.pb.js` 전체 |
   | 5 | `shw_flow.pb.js` | `pb_hooks/shw_flow.pb.js` 전체 |

3. **저장 및 반영**(또는 인스턴스 재시작)합니다. 서버가 시작될 때(`onBootstrap`, DB 초기화 직후·HTTP 리스너가 열리기 **전**)
   훅이 다음을 수행합니다. 재시작 없이 바로 실행하려면 Functions 화면의 **테스트 요청**에서
   `POST /api/shw/admin/init-schema` 를 보내면 됩니다 (슈퍼유저 전용, 결과 JSON `{ ok, created, existing, updated, failed, total, details }`).
   - 없는 `shw_*` 컬렉션만 생성 (21개, 필드·보호 파일·고유 인덱스·API 규칙이 마이그레이션과 동일)
     - v0.3.1 이하에서 업그레이드하는 경우 기존 15개는 그대로 두고 새 `shw_flow_*` 6개만 추가됩니다.
   - `shw_user_keys` 에 숨김 필드 `flow_api_key` 가 없으면 추가
   - `users` 컬렉션 **Create rule** 을 `null`(Superusers only)로 잠금 → 외부 회원가입 차단
     (매 시작 시 확인. 회원가입을 일부러 열어 두려면 파일 안의 `ENFORCE_USERS_CREATE_LOCK` 를 `false` 로)
   - 이미 존재하는 컬렉션은 **절대 수정하지 않음** (스키마가 다르면 `WARN` 로그만 남김)
4. Functions 화면의 **출력**(Hooks Logs) 탭에서 결과를 확인합니다
   (같은 요약이 **Logs** 화면에도 `component = shw_schema` 로 남습니다).

   ```text
   [shw_schema] start (mode=bootstrap)
   [shw_schema] created collection shw_devices
   ...
   [shw_schema] done: ok=true created=21 existing=0 updated=2 failed=0 (shw_* collections present: 21/21) | ...
   ```

   이후 재시작에서는 `ok=true created=0 existing=21 updated=0 failed=0` 과
   `schema already up to date.` 가 출력됩니다.
   `failed=` 가 0이 아니면 `ERROR:` 줄(또는 테스트 요청 응답의 `details.errors`)의 사유를 확인하고 다시 실행하면 됩니다 (멱등).
5. **Collections** 화면에 `shw_*` 21개가 보이는지, `curl -s https://<pb-host>/api/shw/health` 가
   `{"ok":true,...}` 를 반환하는지 확인합니다.
6. (선택) 스키마가 만들어진 뒤에는 `shw_schema.pb.js` 를 비활성화/삭제해도 됩니다. 다시 켜도 아무것도 바꾸지 않습니다.

> PocketBase JSVM 은 `onServe` 를 JS 에 **노출하지 않습니다** (`plugins/jsvm/binds.go` 의
> `excludeHooks := []string{"OnServe"}`). 그래서 훅은 `onBootstrap` 에서 **먼저 `e.next()` 를 호출해** DB·로거·시스템
> 마이그레이션·컬렉션 캐시가 준비된 뒤에 실행되고, `migrate ...` CLI 명령에서는 건너뜁니다. 오류는 로그만 남기고
> 던지지 않으므로 스키마 문제로 인스턴스 시작이 막히지 않습니다.

## 1-B. 설치 — 방법 B: SSH (파일 복사 + 마이그레이션)

1. 파일을 인스턴스의 `pb_migrations/`, `pb_hooks/` 에 복사합니다. (`shw_schema.pb.js` 는 선택 — 있어도 무해)

   ```sh
   cp pb_migrations/1765900000_shw_init.js       <pocketbase>/pb_migrations/
   cp pb_migrations/1765910000_shw_phase3.js     <pocketbase>/pb_migrations/
   cp pb_migrations/1765920000_shw_flow_cache.js <pocketbase>/pb_migrations/
   cp pb_hooks/shw_sync.pb.js     <pocketbase>/pb_hooks/
   cp pb_hooks/shw_s3.pb.js       <pocketbase>/pb_hooks/
   cp pb_hooks/shw_watchers.pb.js <pocketbase>/pb_hooks/
   cp pb_hooks/shw_flow.pb.js     <pocketbase>/pb_hooks/
   ```

2. PocketBase를 재시작(또는 Functions → Reload)합니다. `serve` 시작 시 마이그레이션 3개가 순서대로 자동 적용됩니다.
   수동 적용:

   ```sh
   ./pocketbase migrate up
   ```

3. 확인:

   ```sh
   curl -s https://<pb-host>/api/shw/health
   # {"ok":true,"service":"sinsulhardworker","version":1,"serverTime":"..."}
   ```

## 2. S3 보관함 버킷 만들기 (필수, 1회)

1. `https://<pb-host>/_/` → **S3 Storage** 콘솔에서 버킷 `shw-archive` 를 **Private** 으로 생성합니다.
   - 다른 이름을 쓰려면 `SHW_S3_BUCKET` 환경 변수로 지정합니다
     (소문자·숫자·`-` 3~63자, 정규식 `^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`).
2. 훅은 객체를 `<pb_data>/buckets/<bucket>/<key>` 에 **임시 파일 → rename** 방식으로 원자적으로 기록하므로,
   업로드 즉시 S3 Storage 콘솔에서 보입니다. 버킷이 없으면 업로드는 `412` 로 거절됩니다.
3. **S3 액세스 키는 데스크톱 앱에 절대 넣지 않습니다.** 앱은 `users` 토큰으로 `/api/shw/s3/*` 만 호출하고,
   서버가 `shw_s3_objects` 에서 소유자를 확인합니다 (같은 `(bucket, key)` 는 한 명의 소유자만 가질 수 있음).
4. 키 규칙: `a/b/c.ext` 형태의 상대 경로만 허용. 빈 세그먼트, `.` 으로 시작하는 세그먼트(`..` 포함), `\`, `:`, 제어문자(NUL 등) 금지.
   `users/<내 id>/...` 는 본인 전용 네임스페이스이며, 콘솔에서 직접 올린(인덱스에 없는) 파일은 덮어쓰지 않습니다(`409`).
5. 용량 제한: 업로드 1건 최대 **50 MiB**, 감시기 첨부 다운로드는 `Content-Length` 가 확인된 **20 MiB 이하**만
   (인스턴스 RAM 384 MB 보호).

## 3. 계정 및 보안 체크리스트 (필수)

- [ ] 관리자 UI → `users` 컬렉션에서 **본인 계정을 직접 생성** (이메일 + 비밀번호).
      데스크톱 앱은 이 일반 `users` 계정으로만 로그인합니다. 슈퍼유저 계정·S3 키는 앱에 입력하지 않습니다.
- [ ] `users` 컬렉션 → **API Rules → Create rule** 이 잠금(`null`, "Superusers only")인지 확인 → 외부 회원가입 차단.
      (`shw_schema.pb.js` 훅 또는 init 마이그레이션이 자동으로 잠그지만, 콘솔에서 바꾸지 않았는지 확인)
- [ ] **Settings → Application → User IP proxy headers** 에 `CF-Connecting-IP` 추가
      → Cloudflare Tunnel 뒤에서도 실제 클라이언트 IP 기준으로 rate limit/로그 동작.
- [ ] **Settings → Rate limits** 활성화, `*:auth` 규칙 엄격하게 유지.
- [ ] `shw-archive` 버킷이 **Private** 인지 확인.
- [ ] (필수) `SHW_KEYS_ENC_KEY`(정확히 32자) 설정 → 앱에서 저장한 AI·Flow 키를 AES-256으로 암호화 보관.
      없으면 앱의 키 저장(`PUT /api/shw/keys`)이 `503 shw_keys_encryption_required` 로 거부됩니다.
      설정 후 재시작하면 예전 버전이 평문으로 남긴 키도 자동으로 봉인됩니다.
- [ ] (필수) `SHW_WATCHER_ALLOWED_HOSTS` 에 감시할 사이트만 등록 → 로그인한 사용자가 감시기로 내부망 주소를 조회하지 못하게 막습니다.

## 4. 환경 변수

서버 프로세스 환경(예: 인스턴스의 `instance.env`)에 설정합니다. 값은 로그나 API 응답으로 노출되지 않습니다.

| 변수 | 설명 |
| --- | --- |
| `SHW_S3_BUCKET` | 기본 버킷 이름 (기본 `shw-archive`) |
| `SHW_OPENAI_API_KEY` / `SHW_GEMINI_API_KEY` | 사용자가 앱에서 키를 저장하지 않았을 때 쓰는 대체 AI 키 |
| `SHW_KEYS_ENC_KEY` | 정확히 32자. 앱에서 키를 저장하려면 필요. 저장 키 암호화, 시작할 때 평문 키 자동 봉인 (분실 시 저장된 키 복호화 불가 → 다시 저장) |
| `SHW_ALLOW_PLAINTEXT_KEYS` | `1` 이면 `SHW_KEYS_ENC_KEY` 없이도 키를 평문으로 저장 (예전 동작, 권장하지 않음) |
| `SHW_SNAPSHOT_KEEP` | 기기별로 보관할 DB 스냅샷 개수 (기본 5) |
| `SHW_FLOW_API_BASE` | Flow Open API 베이스 URL (기본 `https://api.flow.team`) |
| `SHW_FLOW_API_KEY` | 서버 대체 Flow 키. 사용자별 `shw_user_keys.flow_api_key` 가 있으면 그것이 우선. **어떤 응답에도 포함되지 않음** (bootstrap 포함) |
| `SHW_WATCHER_ALLOWED_HOSTS` | 쉼표 목록 (`example.com,*.go.kr`). 설정하면 감시기는 이 호스트만 조회. `*.go.kr` 은 하위 도메인만, `go.kr` 은 그 호스트만 일치. 없으면 시작할 때 경고 로그 |
| `SHW_WATCHER_ALLOW_PRIVATE` | `1` 이면 감시기가 사설/루프백 호스트도 조회 (기본: 차단) |

> v0.3.2 부터 `SHW_FLOW_ITEMS_PATH` / `SHW_FLOW_PUBLISH_PATH` / `SHW_FLOW_AUTH_HEADER` / `SHW_FLOW_AUTH_SCHEME` 는
> 사용하지 않습니다 (Flow Open API v2.3.0 경로·헤더가 고정). 남아 있어도 무시됩니다.

AI·Flow 키는 앱 설정에서 저장(`PUT /api/shw/keys` → `shw_user_keys`, 모든 API 규칙 `null`)하거나 위 환경 변수로 대체합니다.
관리자 콘솔에서 `shw_user_keys` 레코드의 숨김 필드 `flow_api_key` 에 직접 넣어도 됩니다 (평문 또는 `enc:v1:` 봉인 값).

## 4-B. Flow 연동 (v0.3.2, Flow Open API v2.3.0)

**키 정책**

- 사용자별 키(`shw_user_keys.flow_api_key`)가 우선이며, 없을 때만 서버 대체 키 `SHW_FLOW_API_KEY` 를 서버 안에서만 사용합니다.
- `GET /api/shw/bootstrap` 의 `keys.flow` 는 **본인이 저장한 키만** 돌려줍니다 (`keys.flowSource`: `"user"` 또는 `""`).
  서버 대체 키는 절대 내보내지 않습니다 (`GET /api/shw/flow/status` 의 `hasServerFallback` 불리언으로만 표시).
- `PUT /api/shw/keys` 의 `flow`: 생략/`null` = 변경 없음, `""` = 삭제, 값 = 저장(`SHW_KEYS_ENC_KEY` 가 있으면 AES 봉인).
  응답에 `hasFlow`, `flowSource`(`user`/`env`/`""`) 포함.
- Flow 관리 화면에서 **User API 키**를 발급할 때 필요한 범위(scope):
  `users.read`(프로젝트·캘린더 조회), `chats.read`(채팅방·메시지 캐시), 채팅 전송 시 `chats.write` (또는 `chats.all`).
  캘린더 일정 생성·프로젝트 게시를 쓰려면 해당 쓰기 권한도 함께 부여하세요.
- 요청 헤더는 `x-flow-api-key: <키>` + `Content-Type: application/json`, 응답은 `{ response: { success, data | error{code,message} } }`
  봉투만 성공으로 인정합니다. 날짜는 Flow 의 `YYYYMMDDHHmmss`(기본 `GMT+09:00`, KST) ↔ UTC ISO 로 변환해 저장합니다.

**24/7 캐시 cron (UTC)** — 모든 작업은 `shw_watcher_locks` 로 중복 실행을 막고(전역 + 사용자·작업별 잠금),
`shw_flow_sync_state.backoff_until` 이 지나기 전에는 해당 사용자·작업을 건너뜁니다.

| cron | 주기 | 내용 |
| --- | --- | --- |
| `shw_flow_chat_sync` | `*/2 * * * *` | `GET /user/chats?cursor=0&size=100` → 채팅방 upsert → `lastMessageDateTime` 이 바뀐 방만 `GET /user/chats/{roomId}/messages?size=50` (이미 있는 `messageId` 에서 중단, 최대 3페이지, 빈 페이지면 `hasNext:true` 라도 중단, 1회 최대 25개 방) |
| `shw_flow_calendar_sync` | `*/10 * * * *` | `GET /user/calendars` + `GET /user/calendars/events?startDateTime=&endDateTime=&pageSize=100` (now-7일 ~ now+42일) → 목록 해시가 바뀐 일정만 `GET /user/calendars/events/{eventSrno}` 상세 조회 → 창 안에서 사라진 일정 삭제 |
| `shw_flow_projects_sync` | `0 */6 * * *` | `GET /user/projects?cursor=0` (커서 페이징) → upsert, 사라진 프로젝트 삭제 |
| `shw_flow_prune` | `30 3 * * *` | 종료 후 30일 지난 일정 삭제, 채팅방별 최신 300개 초과 메시지 삭제 |

- 동기화 대상 사용자: `flow_api_key` 를 저장한 사용자 + (`SHW_FLOW_API_KEY` 가 있을 때만) `POST /api/shw/flow/sync` 를 한 번이라도 실행한 사용자.
- 백오프: `429` 는 `Retry-After`(1분~1시간), `5xx`/연결 실패는 2분부터 2배씩 최대 1시간, `401/403`(키 오류)은 30분.
  상태·오류는 `shw_flow_sync_state` (`job` = `chat` / `calendar` / `projects`) 에 남습니다.
- 만료되는 다운로드 링크(`url`, `attachUrl` 등 `*Url`)는 **절대 캐시하지 않습니다** (첨부는 이름·크기·형식만 저장).
- 메모리(384 MB) 보호: 페이지 크기·페이지 수·상세 조회 수(1회 80건)·실행 시간 예산이 고정되어 있습니다.
- 업스트림 `401/403` 은 앱에 `401` 대신 `502`(`flow_auth_failed`)로 전달됩니다 (PocketBase 토큰 만료와 구분).

## 5. 감시기(Watcher) 설정

`shw_watcher_configs` 는 본인 CRUD가 허용되어 있어 **관리자 콘솔 또는 앱**에서 직접 만들 수 있습니다.
특정 사이트용 코드는 없으며, 모든 대상은 레코드 데이터입니다.

**주소 제한**: `http/https` 만 허용하고, 사설·루프백 IP, `localhost`·`.local`·`.internal` 같은 내부 이름,
IP 변형 표기(`2130706433`, `0x7f000001`, `0177.0.0.1`, `127.1`), IPv6 주소, `nip.io` 같은 와일드카드 DNS 도메인은 거부합니다.
PocketBase JSVM은 DNS 조회 결과와 리다이렉트를 검사할 수 없으므로, 공용 서버에서는 반드시 `SHW_WATCHER_ALLOWED_HOSTS` 를 설정하세요.

| 필드 | 설명 |
| --- | --- |
| `name`, `enabled` | 표시 이름, 사용 여부 |
| `kind` | `http_board` (cron이 처리), `flow_calendar` / `flow_tasks` (앱이 `/api/shw/flow/items` 로 조회) |
| `endpoint_url`, `method`, `headers_json` | 조회할 목록 URL(`http/https`), `GET`/`POST`, 추가 헤더 객체(같은 origin 요청에만 전송) |
| `match_keywords_json` | 키워드 배열 (대소문자 무시 부분 일치). 비어 있으면 새 항목 전부 일치 |
| `deliver_mode`, `deliver_time_kst` | `immediate` 또는 `next_morning` (KST 다음 날 `HH:MM`, 기본 `09:00`) |
| `target_project_ref` | 신호 payload에 담길 대상 프로젝트 참조 (게시는 항상 사용자가 승인) |
| `extra_json` | 추출 규칙 (아래) |

`extra_json` 예시 (모두 선택):

```json
{
  "format": "auto",
  "linkInclude": "/post/",
  "idRegex": "/post/(\\d+)",
  "fetchDetail": true,
  "downloadAttachments": true,
  "maxItems": 50,
  "baselineFirstRun": false
}
```

- JSON 응답: `jsonItemsPath`(예 `data.list`), `jsonFields`(`id`/`title`/`url`/`body`/`attachments` 경로)로 매핑. 생략 시 흔한 필드명을 자동 탐색.
- HTML 응답: `itemRegex`(그룹1=URL, 그룹2=제목) 생략 시 `<a href>` 링크를 추출하고 `linkInclude` 로 거릅니다.
- `fetchDetail: true` 면 새 항목의 상세 페이지를 받아 키워드 판정과 첨부 링크(`attachmentRegex` 또는 기본 문서 확장자) 추출에 사용.
- 일치한 새 항목 → 첨부를 `shw-archive/attachments/YYYY/MM/<sha256 앞16자>_<파일명>` 에 보관 →
  `shw_signals`(`signal_type: "watcher_match"`, `status: "pending"`, `deliver_at`) 생성 → `shw_activity_logs` 기록.
- 중복 방지: `shw_watcher_items (owner, watcher_id, external_id)` 고유 + 신호 `dedupe_key`.

cron `shw_watchers_tick` 은 **UTC** 기준 `*/15 * * * *` (15분마다)이며, `shw_watcher_locks` 잠금(TTL 10분)으로
동시 실행을 막습니다. `deliver_at` 은 항상 UTC로 저장됩니다 (KST = UTC+9, 예: KST 09:00 = UTC 00:00).

## 6. 컬렉션 개요

모든 컬렉션은 `owner`(→ `users`) 기준으로 본인 데이터만 접근 가능합니다.

| 컬렉션 | 쓰기 주체 | 비고 |
| --- | --- | --- |
| `shw_records` | 훅 전용 | 엔티티 최신 상태 `(owner, entity_type, uid)` 고유, revision·soft delete |
| `shw_sync_changes` | 훅 전용 | 소유자별 단조 증가 `seq` 변경 저널 |
| `shw_sync_ops` | 훅 전용 | `(owner, device_id, op_id)` 고유 → push 멱등 처리 |
| `shw_devices` | 훅 전용 | 기기 등록/최근 접속 시각 |
| `shw_user_keys` | 훅/슈퍼유저 전용 | 모든 규칙 `null`, AI 키 + 숨김 `flow_api_key` |
| `shw_templates` | 앱 (본인) | 보호 파일(최대 20MB), `(owner, kind, name)` 고유 |
| `shw_attachments` | 앱 (본인) | 보호 파일(최대 50MB) |
| `shw_device_snapshots` | 앱 (본인) | SQLite 스냅샷(최대 50MB), 수정 불가, 기기별 최근 N개 유지 |
| `shw_signals` | 훅 생성 | `(owner, dedupe_key)` 고유, 상태는 앞으로만 이동 |
| `shw_activity_logs` | 훅 전용 | 변조 방지 활동 로그 (생성/수정/삭제 규칙 `null`), 콘솔에서 열람 |
| `shw_s3_objects` | 훅 전용 | S3 객체 인덱스, `(owner, bucket, object_key)` 고유 |
| `shw_watcher_configs` | 앱/콘솔 (본인) | 감시기 설정 |
| `shw_watcher_items` | 훅 전용 (본인 삭제 가능) | `(owner, watcher_id, external_id)` 고유 |
| `shw_watcher_locks` | 훅 전용 | 모든 규칙 `null` |
| `shw_managed_files` | 앱/콘솔 (본인) | 논리 파일 ↔ S3 객체 매핑, `(owner, logical_key)` 고유 |
| `shw_flow_projects` | 훅 전용 (본인 조회) | Flow 프로젝트 캐시, `(owner, project_id)` 고유 |
| `shw_flow_calendars` | 훅 전용 (본인 조회) | Flow 캘린더 목록 캐시, `(owner, calendar_srno)` 고유 |
| `shw_flow_calendar` | 훅 전용 (본인 조회) | Flow 일정 캐시 (반복 일정은 회차별 1행), `ekey = eventSrno + "_" + startRaw`, `(owner, ekey)` 고유 |
| `shw_flow_chat_rooms` | 훅 전용 (본인 조회) | Flow 채팅방 캐시, `(owner, room_id)` 고유 |
| `shw_flow_chats` | 훅 전용 (본인 조회) | Flow 채팅 메시지 캐시, `(owner, message_id)` 고유, `(owner, room_id, registered_utc)` 인덱스 |
| `shw_flow_sync_state` | 훅 전용 (본인 조회) | 작업별 마지막 성공·오류·`backoff_until`, `(owner, job)` 고유 |

## 7. API 요약

| 메서드 | 경로 | 인증 |
| --- | --- | --- |
| GET | `/api/shw/health` | 없음 |
| GET | `/api/shw/bootstrap?deviceId=&deviceName=&appVersion=` | users |
| PUT | `/api/shw/keys` | users |
| POST | `/api/shw/sync/push` (최대 500건 / 5MB) | users |
| GET | `/api/shw/sync/pull?cursor=0&limit=200` (최대 1000) | users |
| GET | `/api/shw/sync/snapshot/full` | users |
| POST | `/api/shw/s3/upload` (multipart: `bucket`,`key`,`category`,`entityUid`,`filename`,`sha256`,`contentType`,`file`; 최대 50 MiB) | users |
| GET | `/api/shw/s3/list?bucket=&prefix=&category=&limit=200` | users |
| GET | `/api/shw/s3/download?bucket=&key=` | users |
| POST | `/api/shw/logs` (`{category, action, title, detail, status}`) | users |
| GET | `/api/shw/logs?limit=50&category=` | users |
| POST | `/api/shw/watchers/run` → `{checked, discovered, matched, signalsCreated, errors}` | users |
| GET | `/api/shw/signals?status=pending&limit=100&due=1` | users |
| POST | `/api/shw/signals/ack` (`{id, status: delivered\|done\|dismissed}`) | users |
| POST | `/api/shw/signals/emit` (`{signalType, title, payload, deliverAt, dedupeKey}`) | users |
| GET | `/api/shw/flow/status` → `{configured, hasUserKey, hasServerFallback, baseUrl, lastCalendarSync, lastChatSync, lastProjectsSync}` | users |
| POST | `/api/shw/flow/sync` → `{ok, projects, calendars, events, chatRooms, messages, errors}` | users |
| GET | `/api/shw/flow/projects?refresh=1` | users |
| GET | `/api/shw/flow/calendars?refresh=1` | users |
| GET | `/api/shw/flow/calendar?start=ISO&end=ISO&refresh=1` (겹치는 일정, `start` 순, 최대 400일) | users |
| POST | `/api/shw/flow/calendar/events` (`{calendarSrno, eventName, eventBody, allDay, start, end, location, public, publicName, repeatEvents, idempotencyKey}`) → `{ok, eventSrno, repeatSrno, ekey, duplicate}` | users |
| GET | `/api/shw/flow/chats?refresh=1` (`last_message_at` 내림차순) | users |
| GET | `/api/shw/flow/chats/{roomId}/messages?limit=50&refresh=1` (최신 N개를 시간순으로, 최대 300) | users |
| POST | `/api/shw/flow/chats/{roomId}/messages` (`{contents}`) → `{ok, messageId}` | users |
| GET | `/api/shw/flow/items?kind=event\|project&project=&from=&to=&limit=` (캐시된 일정 + 프로젝트 병합) | users |
| POST | `/api/shw/flow/publish` (`{projectRef, title, body, attachmentKeys, idempotencyKey}`) → 업스트림 `POST /user/posts/projects/{projectId}` | users |

- 조회 API 는 캐시를 반환합니다. `refresh=1` 이거나 캐시가 비어 있고 아직 동기화한 적이 없으면 먼저 Flow 에서 가져옵니다
  (백오프 중이면 조용히 캐시만 반환).
- Flow 미설정 시: 베이스 URL 오류 → `503` (`data.code = "flow_not_configured"`), 키 없음 → `412` (`flow_key_missing`).
  업스트림 오류는 `502`(`flow_upstream_error` / `flow_auth_failed` / `flow_upstream_unreachable`, `data.flowCode` = Flow 오류 코드),
  `429`(`flow_rate_limited`, `data.retryAfter`), `404`(`flow_not_found`). API 키는 응답에 절대 포함되지 않습니다.
- 게시·일정 생성·채팅 전송은 앱에서 사용자가 명시적으로 실행한 경우에만 호출하며 `shw_activity_logs` 에 기록됩니다
  (채팅 본문은 로그에 남기지 않음). 같은 `idempotencyKey` 재요청은 이전 결과를 반환합니다.
- 게시 `projectRef` 는 Flow 프로젝트 ID 또는 캐시된 프로젝트 제목입니다. 비공개 S3 첨부는 Flow 가 받을 수 없으므로
  `files: []` 로 보내고, 보관된 첨부 파일명·크기를 본문 끝에 목록으로 덧붙입니다.

실시간 알림: `/api/realtime` 에서 `shw_sync_changes/*`, `shw_signals/*` 토픽을 구독하면
새 변경/신호가 생길 때 이벤트를 받고, 클라이언트는 `pull` / `GET /api/shw/signals` 로 따라잡습니다.

## 8. 제거

> **먼저 `shw_schema.pb.js` 를 비활성화/삭제하세요.** 훅이 켜져 있으면 다음 시작 때 지운 `shw_*` 컬렉션이
> (빈 상태로) 다시 만들어집니다.

웹 콘솔만 쓰는 경우: 훅 5개를 비활성화한 뒤 **Collections** 화면에서 `shw_*` 컬렉션 21개를 삭제합니다
(`shw_*` 끼리는 서로 참조하지 않으므로 순서 무관).

SSH:

```sh
./pocketbase migrate down 3   # flow_cache → phase3 → init 순서로 되돌림
```

`shw_*` 컬렉션과 데이터가 삭제됩니다 (`down 1` 은 Flow 캐시 6개만, `down 2` 는 phase3 까지 삭제).
버킷에 기록된 파일(`<pb_data>/buckets/...`)은 삭제되지 않으므로 필요하면 S3 Storage 콘솔에서 정리하세요.
실행 전에 반드시 백업하세요.

## 9. 테스트

Node.js 22 이상에서 저장소 루트 기준으로 실행합니다. PocketBase 없이 돌아갑니다.

```bash
node --test server/pocketbase/test/*.test.mjs
```

- `schema_parity.test.mjs`: `pb_migrations/*.js` 와 `pb_hooks/shw_schema.pb.js` 가 같은 컬렉션·필드·규칙·인덱스를 만드는지 비교합니다. 한쪽만 고치면 실패합니다.
- `watchers_url.test.mjs`: 감시기 주소 제한(`shw_url_guard` 구간)을 검사합니다.

릴리스 태그 워크플로우는 이 테스트와 Windows `go test`·`go vet` 이 통과해야 빌드합니다.
