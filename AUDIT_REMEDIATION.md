# Исправление замечаний технического аудита clock

Документ описывает, как устранены замечания из [`AUDIT_REPORT.md`](./AUDIT_REPORT.md). Исходный отчёт не менялся.

| | |
|---|---|
| Ревизия аудита | `698acf0486eecb43c4470953eb0f7b3eccb88120` |
| Дата исправлений | 2026-12-21 |
| Окружение | Go 1.27.5 (минимум в `go.mod` — 1.25.12), golangci-lint 2.15.0 (`~/go/bin`), govulncheck 1.9.0, ohmygo 0.3.1, Node.js с npm для `tools/mcp-divoom-lan` |
| Ограничения работы | Без обращения к устройству, Tradernet, платным AI API и серверу; без чтения `.env` и credentials; без commit, push и deploy. Все проверки выполнены на заглушках (`httptest`, fake device, подставные CLI, `sudo` и `systemctl`, синтетические данные). |

Работа шла в два круга:

1. Исправления по `AUDIT_REPORT.md`.
2. Независимое ревью этого diff моделью Codex (gpt-6.3-astra, только чтение). Ревью нашло 27 замечаний: часть исправлений оказалась неполной, а часть утверждений первой версии этого отчёта — неверной. Все 27 разобраны и исправлены (раздел «Ревью Codex»). Таблицы ниже отражают состояние после обоих кругов.

Номера строк соответствуют текущему рабочему дереву. Изменения не закоммичены.

## Итог

| Статус | Кол-во | ID |
|---|---:|---|
| FIXED | 51 | D01–D36, R01–R05, R09, R11–R19 |
| PARTIALLY FIXED | 5 | D37, R06, R07, R08, R10 |
| BLOCKED | 1 | D38 |
| ALREADY FIXED / NOT REPRODUCED / NOT APPLICABLE / DEFERRED | 0 | — |

### Сводка по severity

| Severity | Всего | FIXED | PARTIALLY FIXED | BLOCKED |
|---|---:|---:|---:|---:|
| High | 11 | 11 (D01, D02, D03, D10, D11, D12, D19, D31, D33, R09, R15) | 0 | 0 |
| Medium | 35 | 30 | 4 (D37, R07, R08, R10) | 1 (D38) |
| Low | 11 | 10 | 1 (R06) | 0 |
| **Всего** | **57** | **51** | **5** | **1** |

По ходу работы пользователь разрешил обновить зависимости («обновлять разрешаю»). Поэтому R18 и R19 закрыты обновлением модулей Go и пакетов npm, а не отложены.

### Ключевые цифры до и после

| Показатель | До | После |
|---|---|---|
| ohmygo audit (корень) | 70 баллов, 15 предупреждений | 100 баллов, 0 |
| ohmygo gate --strict | exit 2 (audit fail) | exit 0, все 7 шагов pass |
| Покрытие Go | 73,5% | 92,1% |
| Рендер кадра (портфель, после прогрева) | 129 мс, 18,3 МБ, 3,07 млн аллокаций | 61–69 мс, 9,3–10,6 МБ, 0,88–1,1 млн аллокаций |
| `fit` на строке 2048 рун | 158 мс | 27–33 мкс |
| govulncheck (модули) | 7 записей в `x/image` и `x/text`, недостижимы | 0 |
| npm audit (MCP) | 10 пакетов: 2 critical, 6 high, 2 moderate | 0 |
| Self-test MCP | — | 35/35 |

## Таблица замечаний

Условные обозначения:

- **Перепроверка** — результат повторной проверки на исходном коде. «Подтв.» значит, что дефект подтверждён чтением кода или воспроизведением.
- **Проверка** — какие проверки прошли. Все целевые тесты проходят в общем прогоне `go test -race -shuffle=on ./...` (три прогона подряд, см. раздел «Race detector»).

### Этап 1. Безопасность

| ID | Sev | Перепроверка | Статус | Первопричина | Решение | Файлы и строки | Тесты | Проверка | Остаточный риск |
|---|---|---|---|---|---|---|---|---|---|
| D31 | H | Подтв.: `.env` был 664 плюс ACL группы на чтение и запись | FIXED | Файл создан с umask по умолчанию, `Taskfile` грузил его глобально | `chmod 600 .env`; содержимое не читалось. `dotenv` перенесён в задачи `run`, `preview:live` и `push` с проверкой прав 600. Остальные задачи `.env` не видят. | `.env` (только права); `Taskfile.yml` (переменная `ENV_PRIVATE`, задачи run/preview:live/push); `.env.example` | Проверка `stat` и сценарии 644, 600 и отсутствующего файла | `stat -c '%a %U' .env` → `600 sergey`; `task -n run` | ACL на каталоге проекта не менялись |
| D32 | M | Подтв.: превью создавалось с 0644 | FIXED | `os.WriteFile(out, 0o644)` | `hardening.WriteFileAtomic(path, data, 0o600)`: временный файл в том же каталоге, chmod, fsync, rename. Существующий файл 0644 заменяется файлом 0600. С `--push` без `--out` файл не пишется. | `cmd/clock/main.go:383`; `internal/hardening/hardening.go:169` | `TestPreviewIsPrivate`, `TestPushWithoutOutStaysInMemory`, `TestWriteFileAtomicCreatesPrivateFileAndReplacesWideOne`, `TestWriteFileAtomicMissingDir` | PASS | Каталог после rename не синхронизируется (fsync) — осознанный компромисс для превью |
| D33 | H | Подтв.: маскировался только `SID` верхнего уровня | FIXED | Маскировка по одному ключу; текст ошибок брокера шёл в журнал как есть | `redactBody` рекурсивно разбирает JSON. Ключи нормализуются (`accountId`, `account_id`, `Account-ID` совпадают), маскируются по списку и по подстрокам token/secret/session/login/account. Строки вне белого списка (тикер, валюта, дата, заголовок) заменяются на `[text]`. Тело усекается до 500 байт, не-JSON — только размер, `authByLogin` не логируется никогда. Ошибки API — тип `freedom.APIError`: текст брокера сохраняется, только если это простые слова, иначе `[message withheld]`. `deploy.yml` больше не выводит журнал сервиса. | `internal/freedom/freedom.go:262` (`logResponse`), `:516`, `:532`, `:560`; `internal/freedom/parse.go:73` (`APIError`), `:106` (`safeMessage`); `.github/workflows/deploy.yml` | `TestBodyLoggingRedactsSecrets`, `TestBodyLogMasksFreeTextAndIdentifierVariants`, `TestBodyLoggingOffWritesNoBody`, `TestAPIErrorsWithholdIdentifiers`, `TestRedactBodyNonJSON` | PASS, синтетические маркеры (`user@example.test`, `TEST_MARKER`, `ACC-MARKER` и др.) в журнале и ошибках не найдены | При включённом `FREEDOM_LOG_BODIES` в журнал попадают суммы и тикеры; флаг только для E2E |
| D34 | M | Подтв.: README и `.env.example` описывали `viewOnlyMode:true`, а код по умолчанию запрашивает полную сессию | FIXED | Документация не обновлена после решения E2E от 2026-06-07 | Значение по умолчанию **не менялось** (`FREEDOM_VIEW_ONLY=false`): в ограниченной сессии нет позиций. Документация приведена к фактическому поведению. Сервис при старте пишет в журнал режим сессии. | `cmd/clock/main.go:249`; `README.md` (раздел Freedom24); `.env.example`; `CLAUDE.md` | `TestViewOnlyModeFollowsOption`, `TestWireRespectsOptIns` | PASS | Полная сессия даёт больше прав, чем нужно; защита — сервис шлёт только команды чтения |
| R09 | H | Подтв.: `http://` принимался, редиректы выполнялись с телом и заголовками | FIXED | Нет проверки схемы, `CheckRedirect` по умолчанию | `CheckExternalURL`: только https, http лишь для loopback, userinfo запрещён. Ошибка разбора не цитирует URL. Ошибки конфигурации называют переменную, но не значение. `NoRedirect` на всех клиентах (Tradernet, Claude, OAuth, Open-Meteo, favqs, Divoom). | `internal/hardening/hardening.go:30`, `:35`; `internal/config/config.go:364-376` | `TestCheckExternalURL`, `TestURLErrorsDoNotEchoTheURL`, `TestNoRedirectKeepsPostAndBodyAtOrigin`, `TestLoadExternalURLsRequireHTTPS`, `TestRedirectIsNotFollowed`, `TestInvalidIDsAndHTTPFailures` | PASS | — |
| R10 | M | Подтв.: дочерние CLI наследовали всё окружение сервиса, включая `FREEDOM_PASSWORD` | PARTIALLY FIXED | `exec.Cmd` без `Env` | `hardening.ChildEnv`: allowlist системных переменных и префиксы `CODEX_`/`OPENAI_` для codex и `ANTIGRAVITY_`/`GEMINI_`/`GOOGLE_` для agy. CLI запускаются в своей группе процессов (см. D01). В эталонном юните `ReadWritePaths` сужен до `~/.codex` и `~/.gemini`. | `internal/hardening/hardening.go:118`; `internal/codexusage/codexusage.go:61`; `internal/antigravityusage/antigravityusage.go:61`; `deploy/clock.service` | `TestChildEnvDropsServiceSecrets`, `TestFetchChildEnvironmentIsMinimal` (codex и agy) | PASS | Изоляция окружения проверена. Файловая песочница действует, только когда эталонный юнит установлен на сервер (установка запрещена условиями задачи) |
| R11 | M | Подтв.: stderr до 16 КиБ, текст RPC, тело OAuth и URL с координатами попадали в ошибки | FIXED | Ошибки сторонних систем передавались в `slog` без фильтра | `hardening.Summarize` маскирует bearer, токены, `key=value` и непрозрачные строки от 32 символов и усекает текст. `StripURL` убирает URL из транспортных ошибок Tradernet, Claude, OAuth, Open-Meteo и favqs. Из ошибки OAuth берётся только проверенный код. Тексты брокера — см. D33. | `internal/hardening/hardening.go:95`, `:153`; `internal/freedom/freedom.go:226`; `internal/claudeusage/claudeusage.go:205`; `internal/claudeusage/oauth.go:237`; `internal/favqs/favqs.go:134`; `internal/weather/weather.go:102`; `internal/codexusage/codexusage.go:228`, `:345`; `internal/antigravityusage/antigravityusage.go:186` | `TestSummarizeMasksSecrets`, `TestStripURLRemovesQuery`, `TestErrorsDoNotCarryTheGatewayURL`, `TestFetchRedactsStderr` (codex и agy), `TestFetchErrorOmitsCoordinates`, `TestRefreshErrorDoesNotLeakBody` | PASS | Эвристика не распознает короткие секреты нестандартного вида; `host:port` в ошибке соединения сохраняется для диагностики |
| R12 | M | Подтв.: запись `os.WriteFile` без проверки параллельного обновления | FIXED | Нет атомарности и сверки с файлом | `writeRefreshed` перечитывает файл и пишет, только если refresh token и срок не изменились (иначе остаётся более новый файл CLI). Запись атомарная с правами 0600, остальные ключи сохраняются. Встроенный refresh по-прежнему выключен (`CLAUDE_OAUTH_REFRESH=false`). | `internal/claudeusage/oauth.go:295`; `internal/hardening/hardening.go:169` | `TestRefreshKeepsConcurrentlyRenewedFile`, `TestRefreshPreservesOtherKeysAndPermissions` | PASS | Между сверкой и rename остаётся узкое окно: CLI не берёт блокировку. В production единственный писатель — CLI |
| R15 | H | Подтв.: файловые инструменты MCP читали любой путь | FIXED | Ограничение `DIVOOM_ASSET_ROOT` было необязательным | Файловые инструменты работают только при заданном `DIVOOM_ASSET_ROOT`. Путь проходит realpath, файл открывается с `O_NOFOLLOW`, через `/proc/self/fd` проверяется, что он внутри каталога. Читаются только обычные файлы с лимитом размера. Корень — отдельный `assets/divoom`, а не корень проекта с `.env`. | `tools/mcp-divoom-lan/src/index.ts:62-76`, `:846-921`; `.mcp.json`; `.mcp.json.example`; `assets/divoom/README.md` | `scripts/security-selftest.mjs` | 35/35; `npm run check` и `npm run build` проходят | Без `/proc` (не Linux) остаются проверки realpath и `O_NOFOLLOW` |
| R16 | M | Подтв.: allowlist по host без порта; редиректы выполнялись | FIXED | Политика цели проверяла только имя хоста | Allowlist пар `host:port`; голый host означает порт `DIVOOM_DEVICE_PORT`; пустой список разрешает только `DIVOOM_DEVICE_HOST:PORT`; без настроек все вызовы запрещены. `redirect: "error"`. | `tools/mcp-divoom-lan/src/index.ts:58`, `:729-822`, `:954` | `security-selftest.mjs` | 35/35 | — |
| R17 | M | Подтв.: ответ устройства читался целиком; ошибки выглядели как успех | FIXED | Нет лимита и признака успеха; предварительное чтение принимало любой 2xx | `DIVOOM_MAX_RESPONSE_BYTES` (по умолчанию 4 МиБ) с прерыванием запроса; в ответах поле `ok`. `watchface_patch_local` пишет, только если предварительное чтение вернуло JSON-объект с числовым `ReturnCode 0` и непустым `ItemList`. `watchface_raw_command` с `Channel/SetAmbientLight` требует все пять полей состояния. | `tools/mcp-divoom-lan/src/index.ts:68`, `:804`, `:994`, `:1185`, `:1487`, `:1689` | `security-selftest.mjs` (`patch`, `patch2`, `patch3`, `ambient`, `ambient2`) | 35/35; stdio `initialize` и `tools/list` отдают 18 инструментов | — |

### Этап 2. Финансовые данные и Tradernet

| ID | Sev | Перепроверка | Статус | Первопричина | Решение | Файлы и строки | Тесты | Проверка | Остаточный риск |
|---|---|---|---|---|---|---|---|---|---|
| D10 | H | Подтв. | FIXED | Ошибка конвертации давала исходную сумму с меткой EUR; пробелы в курсах заполнялись построчными `currval`, которые расходятся между строками | `rubRates.convert` возвращает признак успеха. Курсы берутся **только** из `money_detailed` (плюс RUB=1); `currval` не читается вовсе, поэтому итог не зависит от порядка позиций. Без курса тотал и позиции остаются в исходной валюте со своим символом; EUR ставится только после успешной конвертации. Веса считаются в RUB. | `internal/freedom/parse.go:235`, `:257`, `:436`, `:497` | `TestParseUserPositionsCurrencyHonesty`, `TestRatesDoNotDependOnPositionOrder` | PASS | Если Tradernet перестанет отдавать `money_detailed`, тотал будет показан в валюте брокера, а не в EUR |
| D11 | H | Подтв. | FIXED | `float64` по умолчанию 0, ошибки разбора терялись; сумма могла получить валюту другого блока; ручная сумма давала ложный 0 | Тип `flexFloat` различает «нет», «ошибка» и «значение», отвергает NaN и Inf. Обязательные поля позиции проверяются. `accountTotal` берёт сумму и валюту **одной парой из одного блока** (`net_assets`, иначе `totals`); блок без валюты или с плохой суммой пропускается, а если полного блока нет — ошибка. Ручная сумма (нет ни одного блока) требует и `pos`, и `acc` и учитывает рыночную стоимость бонусных акций (их карточки по-прежнему скрыты). Настоящий 0 сохраняется. | `internal/freedom/parse.go:26`, `:283`, `:334`, `:389`, `:436` | `TestFlexFloat`, `TestParseUserPositionsRejectsMissingData`, `TestParseUserPositionsTotalFallback`, `TestTotalKeepsItsOwnCurrency`, `TestHandSumCountsBonusSharesAndNeedsBothBlocks` | PASS | Строка без `open_bal` не скрывается как бонусная, а делает портфель устаревшим (см. «Оставшиеся проблемы») |
| D12 | H | Подтв. | FIXED | Повторный отказ после re-login возвращал пустой ответ без ошибки | `withSession` выполняет ровно один повторный вход. Повторный отказ — `errSessionRejected`. | `internal/freedom/freedom.go:87`, `:371` | `TestRepeatedRejectionIsAnError`, `TestLoginFailureIsReportedAndRetriedAfterTheDelay` | PASS | — |
| D13 | M | Подтв. | FIXED | Статус HTTP не учитывался; 401 с нечитаемым телом становился обычной ошибкой чтения | Тип `HTTPError`. Статус проверяется **до** результата чтения тела: 401 вызывает повторный вход даже при обрезанном или слишком большом теле. Прочие статусы повторного входа не вызывают. | `internal/freedom/freedom.go:78`, `:226` | `TestPortfolioReauthOnHTTP401`, `TestNonAuthHTTPErrorIsNotRetried`, `TestUnauthorizedWithBrokenBodyStillRelogs` | PASS | — |
| D14 | M | Подтв. | FIXED | Каждый вызывающий входил сам; после неудачного входа каждый ожидающий входил заново | Семафор `authSem` и счётчик поколения: параллельные отказы одной сессии дают один `authByLogin`. Неудачный вход запоминается на `loginRetryDelay` (1 мин): ожидающие запросы и остаток пачки котировок получают ту же ошибку. Отмена контекста одного вызывающего не блокирует остальных. | `internal/freedom/freedom.go:59`, `:93`, `:328` | `TestConcurrentRejectionsShareOneLogin`, `TestFailedLoginIsSharedByWaitersAndTheQuoteBatch`, `TestCancelledLoginIsNotShared`, `TestLoginFailureIsReportedAndRetriedAfterTheDelay` | PASS | После смены пароля новый вход возможен через минуту |
| D15 | M | Подтв. | FIXED | Ожидание на `sync.Mutex` не учитывало контекст | Семафор с `select` по `ctx.Done()`. | `internal/freedom/freedom.go:328` | `TestLoginWaitHonoursContext` | PASS | — |
| D16 | M | Подтв. | FIXED | Нулевой `pcp` считался «нет данных»; отсутствующий процент рисовался как 0.00% | `quoteDelta`: присутствующий `pcp`, включая 0, имеет приоритет; порядок `pcp` → `ltp−ClosePrice` → `chg` сохранён. `model.Delta` получил флаги `PctMissing` и `AbsMissing`. Если известно только абсолютное изменение, подпись показывает его («▲ +€0.40»), если ничего — «• —». | `internal/freedom/parse.go:753`; `internal/model/model.go:27`, `:38`; `internal/render/draw.go:299` | `TestParseQuote`, `TestMissingPercentIsNotAFlatDay`, `TestDeltaChipNeverInventsAFlatDay`, `TestDeltaWithMissingParts`, `TestRenderStates` (unknown) | PASS, превью проверены визуально | — |
| D17 | M | Подтв. | FIXED | Ошибка `json.Unmarshal` отбрасывалась; цена 0 и NaN проходили; ошибка во вложенном блоке не замечалась | `parseQuote` возвращает ошибку декодирования, требует конечную цену больше нуля и проверяет `error`/`errMsg` на верхнем уровне и в блоках `result` и `info`. | `internal/freedom/parse.go:695` | `TestParseQuote`, `TestQuoteErrorInNestedBlockRejectsTheQuote` | PASS | — |
| D18 | M | Подтв. | FIXED | Нулевые значения структур неотличимы от данных | Обязательные поля Open-Meteo читаются в указатели, неполные точки пропускаются. Появился `model.Freshness`. На экране «—» и «нет данных» до первого успеха; настоящие 0 °C и нулевой баланс отображаются. Неизвестная дельта — см. D16. | `internal/weather/weather.go:62`, `:124`; `internal/model/model.go:170`; `internal/render/header.go:43`; `internal/render/pages.go:71` | `TestFetchRejectsIncompleteData`, `TestFetchKeepsRealZeroAndSkipsGaps`, `TestRenderStates` (empty, partial, unknown) | PASS | — |
| D19 | H | Подтв. | FIXED | Не хранилось время успешного обновления и признак сбоя | `store` хранит `Updated` по каждому блоку и котировке плюс признак сбоя. Блок устаревает после сбоя или через `max(3×интервал, 2 мин)`. Старше `model.MaxDataAge` (24 ч) не показываются погода, портфель, рынки (рендер), **новости и лимиты AI** (снимок). Цитата дня — документированное исключение. У каждого символа есть карточка, **даже если первый запрос котировок упал целиком**. Больше 4 ETF или 3 пар — ошибка конфигурации. | `internal/app/store.go:164`, `:209`, `:219`; `internal/app/app.go:1052`; `internal/render/render.go:47`, `:153`; `internal/model/model.go:157`; `internal/config/config.go:333` | `TestStoreStaleness`, `TestDayOldNewsAndUsageAreHidden`, `TestMarketCardsExistWhenTheFirstRoundFails`, `TestDoMarketsGivesEveryConfiguredSymbolACard`, `TestUnavailableSourcesKeepLastData`, `TestLoadMarketsCapacity`, `TestRenderStates` | PASS | — |
| D20 | L | Подтв. | FIXED | Ошибка формата давала пустой список без ошибки | `extractNews` различает пустой массив и неизвестный формат. Пустая `qotd` — ошибка. При ошибке остаётся предыдущий блок с меткой; новости старше 24 ч скрываются. | `internal/freedom/parse.go:563`; `internal/favqs/favqs.go:99`; `internal/app/app.go:991`, `:1006`; `internal/app/store.go:164` | `TestExtractNewsShapes`, `TestFetchRejectsUnusableAnswers`, `TestUnavailableSourcesKeepLastData`, `TestDayOldNewsAndUsageAreHidden` | PASS | — |
| D21 | L | Подтв. | FIXED | Валюта котировки пары всегда «₽» | Валюта берётся из пары (`EUR/USD` → `$`). Заголовок «КУРСЫ К РУБЛЮ» ставится, только если все пары рублёвые, иначе «КУРСЫ ВАЛЮТ». | `internal/app/app.go:1120`; `internal/model/model.go:293`; `internal/render/pages.go:212` | `TestPairQuoteCurrency`, `TestFreshAndHeadings`, `TestCurrencySymbol` | PASS | — |
| R03 | M | Подтв.: последние символы систематически не успевали | FIXED | Последовательный обход с фиксированным порядком | Стартовый символ ротируется между вызовами. Бюджет котировки — `min(6 с, остаток / число оставшихся)`. Частичный результат сохранён. | `internal/freedom/freedom.go:448`, `:493` | `TestQuotesRotateAndShareTheBudget`, `TestQuotesCancelledContext` | PASS | — |

### Этап 3. Concurrency, lifecycle и устройство Divoom

| ID | Sev | Перепроверка | Статус | Первопричина | Решение | Файлы и строки | Тесты | Проверка | Остаточный риск |
|---|---|---|---|---|---|---|---|---|---|
| D01 | H | Подтв.: внук держал pipe, `Wait` ждал без ограничения; помощники CLI переживали опрос | FIXED | Наследование stdout внуком; нет `WaitDelay`; отмена убивала только прямого потомка | stdout через `os.Pipe`; `context.AfterFunc` закрывает чтение при отмене; `WaitDelay`; `exec.ErrWaitDelay` после чистого выхода допустим. CLI запускаются в своей группе процессов (`hardening.IsolateProcessGroup`): отмена убивает всю группу, а помощники, пережившие CLI, добиваются до возврата `Fetch`. | `internal/hardening/procgroup_unix.go:25`; `internal/codexusage/codexusage.go:62-63`, `:95`, `:113`, `:123`; `internal/antigravityusage/antigravityusage.go:66-67`, `:75` | `TestIsolateProcessGroupReapsHelpers`, `TestIsolateProcessGroupCancelKillsTheGroup`, `TestFetchKillsHelpersItLeavesBehind` (codex и agy, успех и отмена), `TestFetchCancellationWithLingeringGrandchild`, `TestFetchSucceedsDespiteLingeringGrandchild`, `TestFetchToleratesLingeringHelper` | PASS; без изоляции группы новые тесты падают (проверено); после прогона нет оставшихся `sleep` | Процесс, сменивший группу (`setsid`) сам, не будет убит; на не-Unix — только `WaitDelay` |
| D02 | H | Подтв. | FIXED | «On» шёл на отменённом контексте; признак незавершённого восстановления жил только в памяти; при остановке тик мог начать новый кадр | `screenOffPending` ставится до «off». «On» отправляется на `WithTimeout(WithoutCancel(ctx), min(DeviceTimeout, 15 с))` и повторяется на тиках и при остановке, пока не подтвердится. Признак сохраняется в `CLOCK_STATE_DIR`/`STATE_DIRECTORY` (`screen-off-pending`, 0600) до «off» и удаляется после подтверждённого «on»; новый процесс подхватывает его при старте. После тика повторно проверяется остановка; во время остановки новое «on» не начинается, этим занимается `restoreScreen`. | `internal/app/app.go:280`, `:380`, `:409`, `:438`, `:463`, `:485`, `:501`; `internal/config/config.go:298`; `deploy/clock.service` (`StateDirectory=clock`) | `TestScreenMarkerSurvivesRestart` (два экземпляра `App`), `TestNoStateDirKeepsTheMarkerInMemory`, `TestNoFrameAfterShutdown`, `TestRecoveryTurnsTheScreenBackOnWhenCancelled`, `TestScreenOnIsRetriedUntilConfirmed` | PASS; без проверки после тика `TestNoFrameAfterShutdown` падает (проверено) | Без каталога состояния признак не переживает перезапуск (так задумано, задокументировано) |
| D03 | H | Подтв.: слот выбирался как `frame % 2` | FIXED | Слот не связан с фактическим состоянием экрана | Слот переключается только после подтверждённых patch и select. При сбое patch повторяется тот же неактивный циферблат. При старте и после неясного select сервис читает активный id (`CurrentClockID`, read-only `GetLocalClockInfo`); **неудачное чтение оставляет ресинхронизацию включённой**, и следующий кадр спрашивает снова. Двойной буфер, `PatchLocalClockInfo` и ItemList сохранены, `ReplaceDialBg` не используется. | `internal/app/app.go:536`, `:574`; `internal/divoom/divoom.go:295` | `TestFailedWriteRetriesTheOffScreenDial`, `TestFailedSelectRereadsTheDialOnScreen`, `TestStartupPicksTheDialThatIsNotOnScreen`, `TestUnreadableScreenIsAskedAgain` | PASS на fake device, моделирующем no-op повторного select | Пока чтение не удаётся, кадры чередуются вслепую: не меньше половины select реальны. Проверка на устройстве — в списке ручных |
| D04 | M | Подтв. | FIXED | Нет валидации пары ID | Отрицательные ID, совпадающие A/B и B без A — ошибка старта. `createDial` отвергает ID второго циферблата. | `internal/config/config.go:324`, `:328`; `internal/app/app.go:601` | `TestLoadClockIDPairs`, `TestCreateRejectsTheIDOfTheOtherDial` | PASS | — |
| D05 | M | Подтв. | FIXED | `map[string]any` без проверки полей; отсутствие `ReturnCode` = 0 | Типизированные ответы: `ReturnCode`, `ClockId`, `Brightness` обязательны и проверяются по диапазону. `{}`, `null`, строковый код и массив — ошибки. | `internal/divoom/divoom.go:239`, `:295`, `:343`, `:498` | `TestIncompleteAnswersAreNotSuccess`, `TestFieldPresenceAndRange`, `TestInvalidIDsAndHTTPFailures` | PASS | — |
| D06 | M | Подтв. | FIXED | Любая ошибка кадра считалась сбоем устройства | `PushError` со стадией; ошибки рендера не учитываются; между восстановлениями пауза 5 мин. | `internal/app/app.go:370`, `:380` | `TestRenderFailureDoesNotPowerCycle`, `TestRecoveryRespectsCooldown` | PASS | — |
| D07 | M | Подтв. | FIXED | Горутины не отслеживались; остановка не имела общего предела | `WaitGroup` для фетчеров и планировщиков; `waitWorkers` с бюджетом 10 с; затем одна ограниченная попытка `restoreScreen` (≤ 15 с). После тика остановка проверяется ещё раз, поэтому новые кадры после SIGTERM не начинаются. Общий предел: текущая операция устройства (отменяется) + 15 с + 10 с + 15 с. | `internal/app/app.go:225`, `:280`, `:311`, `:501` | `TestRunLifecycle`, `TestRunShutdownIsBounded`, `TestNoFrameAfterShutdown`, `TestServeStopsOnCancelledContext` | PASS | — |
| D08 | M | Подтв. | FIXED | Пустое значение не отличалось от отсутствующего | `envReader.raw`: `KEY=` отключает расписание, отсутствие ключа даёт значение по умолчанию. | `internal/config/config.go:438` | `TestLoadSchedulePresence` | PASS | Изменение поведения, см. «Обратная совместимость» |
| D09 | L | Подтв. | FIXED | Повтор эффекта допускался; эффект на экране не учитывался | `AmbientLook` выбирает из пула без предыдущего эффекта. При старте планировщик запоминает горящий эффект. `clock --ambient on` сначала читает подсветку и не повторяет её текущий эффект. | `internal/app/ambient.go:59`, `:136`; `cmd/clock/main.go:310` | `TestAmbientLookAvoidsRepeatingTheEffect`, `TestSyncAmbientRemembersTheEffectOnScreen`, `TestAmbientExitStatus/on_never_repeats_the_effect_already_lit` | PASS | Если в `AMBIENT_EFFECTS` один эффект, повтор неизбежен |
| R01 | M | Подтв. | FIXED | Последовательный старт: Ping, потом все источники без ограничения | Планировщики стартуют первыми; Ping идёт параллельно с загрузкой данных; ожидание первичных данных ≤ 15 с; `periodic` запускает задачу сразу; отмена до первого кадра — выход. | `internal/app/app.go:225`, `:298`, `:737`, `:754` | `TestRunLifecycle`, `TestRunStopsBeforeTheFirstFrame`, `TestPrimeFetchesEverySourceOnce`, `TestPeriodicRunsAtOnceAndStops` | PASS | — |
| R02 | M | Подтв. | FIXED | Повторы не знали о следующей точке; следующая точка считалась от часов после записи, и медленная операция у границы её пропускала | `applyWithRetry`: дедлайн `min(retryDeadline, следующая точка)`. `followSchedule` отсчитывает точки от их собственного времени: операция, пережившая границу (старт в 22:29:55), не пропускает 22:30, точка применяется сразу. После долгого простоя применяется только последняя наступившая точка. Стартовое чтение подсветки и проверочные чтения ограничены следующей точкой (`deviceCtx`). Расчёт по wall clock. | `internal/app/app.go:807`, `:834`, `:871`; `internal/app/ambient.go:17`, `:59`, `:108` | `TestFollowScheduleNeverSkipsAPointItOverran`, `TestDeviceCtxEndsAtTheNextPoint`, `TestApplyWithRetryStopsAtTheNextPoint` | PASS | — |
| R04 | M | Подтв. | FIXED | Снимок отдавал общие срезы | Сеттеры и `snapshot` делают глубокие копии (`cloneWeather`, `clonePortfolio`, `slices.Clone`). | `internal/app/store.go:103-160`, `:233` | `TestStoreIsolatesNestedSlices` | PASS, race | — |
| R06 | L | Подтв. | PARTIALLY FIXED | Разовая отправка и сервис независимо управляли циферблатами | `PushOnce` пишет неактивный циферблат пары и выбирает его. Выход с кодом 1 (`ErrRedrawUnconfirmed`), если закреплён только A и он на экране **или если активный id не прочитался**. Только `DIVOOM_CLOCK_ID_B` без A — ошибка конфигурации. Единственный владелец записи задокументирован. | `internal/app/app.go:644`; `internal/config/config.go:328`; `.env.example`; `README.md` | `TestPushOnce` (8 случаев плюс неудачный patch), `TestPushToTheDialOnScreenFails`, `TestLoadClockIDPairs` | PASS | Межпроцессной блокировки нет: `--push` при работающем сервисе может сдвинуть слот на один кадр; сервис восстановится сам через ресинхронизацию |

### Этап 4. Claude, Codex и Antigravity

| ID | Sev | Перепроверка | Статус | Первопричина | Решение | Файлы и строки | Тесты | Проверка | Остаточный риск |
|---|---|---|---|---|---|---|---|---|---|
| D22 | M | Подтв. | FIXED | Статус не проверялся | 200 и 429 — usage; 401 — `ErrUnauthorized`; прочие статусы — ошибка. | `internal/claudeusage/claudeusage.go:178` | `TestFetchStatusHandling`, `TestFetchWithoutRefreshReportsUnauthorized` | PASS | — |
| D23 | M | Подтв. | FIXED | Любое число принималось | `parseWindow`: конечное значение в [0; 1,5]; значения больше 1 приводятся к 1; остальное — ошибка. | `internal/claudeusage/claudeusage.go:249` | `TestParseUsageValidation` | PASS | — |
| D24 | M | Подтв. | FIXED | Ошибка чтения тела отбрасывалась (`_`) | `hardening.ReadBody` с лимитом 1 МиБ; без полного тела токен не записывается; в ошибку попадает только OAuth-код. | `internal/claudeusage/oauth.go:48`, `:217`, `:239` | `TestRefreshErrorDoesNotLeakBody` | PASS | — |
| D25 | M | Подтв. | FIXED | Отсутствие окон считалось успехом; ответ только с 5-часовым окном давал пустую панель | `parseResult` требует окно 5h или weekly. Панель Codex показывает недельное окно, а если в ответе есть только 5-часовое — его, с подписью «5 ЧАСОВ» (`render.codexSlot`). | `internal/codexusage/codexusage.go:252`; `internal/render/pages.go:358` | `TestParseResultRejectsUnknownWindows`, `TestCodexSlotShowsTheWindowItHas`, `TestRenderStates` (unknown) | PASS, превью проверено визуально | — |
| R13 | M | Подтв. | FIXED | `jq … \|\| echo 0`: ошибка чтения выглядела как истечение; файл срока мог принадлежать не тому профилю, который обновляет CLI | Проверка `jq` и исполняемого `CLAUDE_BIN` при старте. `read_exp_ms` различает ошибку чтения и истёкший срок; при ошибке чтения файл перечитывается через 60 с, `claude` не вызывается. Срок читается из профиля CLI (`CLAUDE_CONFIG_DIR`, по умолчанию `~/.claude`); если `CLAUDE_CREDENTIALS_PATH` указывает на другой файл, скрипт завершается до вызова CLI. `CLAUDE_REFRESH_MAX_SLEEP` — положительное целое, `CLAUDE_REFRESH_GRACE_SECONDS` — неотрицательное. `timeout -k 10 90`, backoff 15 мин → 2 ч. | `deploy/claude-token-refresh.sh` | Сценарии с подставным `claude`: истёкший токен (1 вызов, успех), битый JSON и нет `expiresAt` (0 вызовов), нет бинаря, чужой профиль, `MAX_SLEEP=0`, `GRACE=-1` (выход 1, 0 вызовов), тот же файл другим путём (работает) | `bash -n`; сценарии пройдены | shellcheck не установлен |
| R14 | L | Подтв. | FIXED | Флаги вне `--once` молча игнорировались | `parseArgs`: режимы взаимоисключающие; `--fake`, `--push`, `--frame`, `--out` только с `--once`; лишние аргументы, `--frame` < 0, пустой `--out` — выход 2 до любого ввода-вывода. | `cmd/clock/main.go:94`, `:155` | `TestArgumentErrorsDoNoIO`, `TestParseArgsDefaults`, `TestRefreshTokenNeedsExplicitOptIn` | PASS | — |

Политика OAuth не менялась: обновление через официальный CLI оставлено, встроенный refresh выключен по умолчанию. Реальных запросов к платным API не было.

### Этап 5. Рендеринг и производительность

| ID | Sev | Перепроверка | Статус | Первопричина | Решение | Файлы и строки | Тесты | Проверка | Остаточный риск |
|---|---|---|---|---|---|---|---|---|---|
| D26 | M | Подтв. | FIXED | Индекс элемента вычислялся от номера кадра, а не от оборота страницы | `rotation(frame, pages)` возвращает страницу и номер её оборота; новости и цитаты сдвигаются по обороту. | `internal/render/render.go:115`; `internal/render/pages.go:449` | `TestRotationShowsEveryItem` | PASS | — |
| D27 | M | Подтв.: 158 мс на 2048 рун | FIXED | Линейное укорачивание с полным измерением на каждом шаге | Ограничение 256 рун и двоичный поиск по границам рун. | `internal/render/draw.go:183`, `:199` | `TestFitIsBoundedAndCorrect`, `TestClipRunes`, `BenchmarkFit` | 158 мс → 27–33 мкс | — |
| D28 | L | Подтв.: при 6 строках календаря автор накладывался | FIXED | Высота цитаты не учитывала место под автора | `calendarRows` и `calendarBottom`; `layoutQuote` резервирует строку автора и уменьшает кегль 26/36 → 22/31; автор обрезается через `fit`. | `internal/render/calendar.go:18`; `internal/render/pages.go:495`, `:524` | `TestQuoteNeverOverlapsItsAuthor` (месяцы на 4, 5 и 6 строк) | PASS | — |
| D29 | L | Подтв. | FIXED | Минуты округлялись с добавлением единицы | Округление вверх только при остатке; ровно 60 мин → «1ч 00м». | `internal/render/draw.go:135` | `TestHumanizeUntil` | PASS | — |
| D30 | M | Подтв. | FIXED | Результат сверки игнорировался | `--ambient` возвращает `errAmbientMismatch` (exit 1), если прочитанное состояние не совпало с запрошенным. `--push` возвращает `ErrRedrawUnconfirmed` (exit 1), если перерисовка невозможна или не подтверждена (активный id не прочитан). | `cmd/clock/main.go:310`; `internal/app/app.go:644` | `TestAmbientExitStatus`, `TestPushToTheDialOnScreenFails`, `TestPushOnce` | PASS | — |
| R05 | L | Подтв.: 93% аллокаций в `gg.colorLerp` фона | FIXED | Неизменяемый фон с градиентами рисовался на каждый кадр | Фон рисуется один раз (`sync.Once`) и копируется в кадр. `encodeJPEG` перебирает качество на двух буферах. `buildMultipart` пишет потоком без промежуточной копии. Цели 110 КиБ и 500 КиБ сохранены. | `internal/render/render.go:130`, `:221`; `internal/divoom/divoom.go:520` | `TestBackgroundCacheIsExactAndIsolated`, `TestEncodeJPEGBudget`, `TestPatchUploadsExactBytes`, `BenchmarkRender`, `BenchmarkBuildMultipart` | Цифры в разделе «Производительность» | Оставшиеся аллокации — градиенты карточек и текст в `gg` |

Проверенные состояния (только синтетические данные, `TestRenderStates`; переменная `CLOCK_RENDER_PREVIEW_DIR` сохраняет превью):

- все 4 страницы;
- пустые, частичные, устаревшие и просроченные данные;
- данные без дельты и с неизвестной дельтой;
- Codex только с 5-часовым окном;
- длинные строки;
- месяцы на 6 строк.

Превью до и после сравнены визуально: стиль, палитра, шрифты, кириллица и раскладка сохранены. Изменились:

- подпись подвала («кадр HH:MM:SS» вместо «обновлено»);
- новые метки «УСТАРЕЛО» и «нет данных»;
- подпись «• —» для неизвестной дельты.

### Этап 6. Архитектура, тесты, CI, документация и зависимости

| ID | Sev | Перепроверка | Статус | Первопричина | Решение | Файлы и строки | Тесты | Проверка | Остаточный риск |
|---|---|---|---|---|---|---|---|---|---|
| D35 | M | Подтв.: 73,5%, критические пути 0% | FIXED | Не было интеграционных тестов `Run` и CLI | Тесты `Run` с fake device, отменой, бюджетами готовности и остановки; `cmd/clock` через `run()` с изолированным окружением и fake Frame на `httptest`; реальный multipart `PatchDialBg`; повторный вход Tradernet; `Portfolio`, `News`; подставные CLI с внуками. | `internal/app/remediation_test.go`, `review_test.go`; `cmd/clock/main_test.go`; `internal/divoom/divoom_test.go`; `internal/freedom/client_test.go`, `review_test.go` | см. этапы 2–3 | 92,1% всего, `cmd/clock` 83,7%, `app` 94,0% | — |
| D36 | L | Подтв. | FIXED | `config.Load` читал реальное окружение | `LoadFrom(lookup)`; тесты используют изолированную карту. В CLI-тестах `testEnv`, порт устройства 1, live-интеграции отключены. | `internal/config/config.go:202` | `TestLoadIgnoresProcessEnvironment`, `TestLoadDefaultCredentialsPathFromHome`, `TestLoadValidDefaults` | PASS при заданных `FREEDOM_*` и `CLAUDE_*` в окружении | — |
| D37 | M | Подтв. | PARTIALLY FIXED | deploy содержал урезанную копию проверок CI | `ci.yml` вызывается из `deploy.yml` через `workflow_call`. В CI: gofmt, `go mod tidy -diff`, `go mod verify`, govulncheck v1.9.0 (закреплён), матрица Go (`go.mod` и stable), статическая сборка, `bash -n` и тест deploy-скрипта; live-тесты выключены. `task audit` теперь только читает (`fmt:check` вместо `gofmt -w`) и повторяет шаги CI, включая статическую сборку и `deploy:test`; govulncheck запускается той же версией, что в CI. | `.github/workflows/ci.yml`; `.github/workflows/deploy.yml`; `Taskfile.yml` (`fmt:check`, `vuln`, `build:static`, `deploy:test`, `audit`) | `deploy/test-remote-swap.sh` | YAML разобран, yamllint без ошибок; все шаги выполнены локально | Workflow в GitHub Actions не запускались (push запрещён). Отличия `task audit` от CI: тесты идут на установленном Go, а не на матрице, и линтер берётся из `PATH`, а не закреплённый v2.15.0 (указано в Taskfile) |
| D38 | M | Подтв.: gitlink `25273d1` без `.gitmodules`, ревизии нет в upstream | BLOCKED | Локальная ревизия MCP не опубликована | Документировано в README: чистый клон получает upstream без ограничений; `npm ci`, сборка и self-test. История вложенного репозитория не трогалась. | `README.md` (раздел «Установка и настройка») | — | — | Нужно решение владельца: опубликовать ревизию в доступный форк, добавить `.gitmodules` и закоммитить изменения вложенного репозитория (commit и push запрещены условиями задачи) |
| R07 | M | Подтв. | PARTIALLY FIXED | `systemctl is-active` через 3 с не подтверждал запуск; откат не проверялся и обрывался вместе с SSH | `sd_notify`: `READY=1` и `STATUS` после первого кадра или со статусом `degraded: first frame still pending` через 90 с (`readyBudget`), один раз. Запись в сокет ограничена 1 с. Эталонный юнит: `Type=notify`, `TimeoutStartSec=150`, комментарий учитывает 4 обращения к устройству. Деплой через `deploy/remote-swap.sh`, запущенный на сервере в отвязке от SSH (`setsid nohup`, `flock`). Скрипт ставит релиз, проверяет здоровье 20 с и только тогда записывает `clock.good`. Иначе он возвращает `clock.good`, выполняет `reset-failed`, повторно проверяет здоровье и пишет статус `ok` / `rolled-back` / `rollback-failed`. Workflow опрашивает статус и журнал сервиса не выводит. | `cmd/clock/main.go:400`, `:419`; `internal/app/app.go:225`, `:328`; `deploy/clock.service`; `deploy/remote-swap.sh`; `deploy/test-remote-swap.sh`; `.github/workflows/deploy.yml` | `TestNotifyReady`, `TestNotifyDoesNotBlockOnAFullSocket`, `TestReadinessHasABudget`, `TestRunLifecycle`; `deploy/test-remote-swap.sh` (6 сценариев) | PASS; без `reset-failed` сценарий start-limit падает (проверено); фоновый запуск возвращает управление сразу (проверено) | Юнит на сервере не установлен (systemd менять запрещено); workflow не запускался в Actions |
| R08 | L | Подтв. | PARTIALLY FIXED | Приложение собирало словари прошивки | Типизированный `divoom.ClockItem`; сериализация в `divoom`; `ClockItems` строит типизированный слой часов по геометрии рендера; разовая отправка и цикл используют один `show`. Формат на проводе неизменен. | `internal/divoom/divoom.go:85`; `internal/app/app.go:91`, `:678` | `TestWireFormatUnchanged` (golden против прежней кодировки map), `TestClockItemsFollowTheRendererSlot` | PASS | Интерфейс `Device` не разделён на узкие: для небольшого сервиса это лишняя абстракция (CLAUDE.md: «не over-engineer'ить»); один fake покрывает все сценарии |
| R18 | L | Подтв.: 7 записей, недостижимы | FIXED | Устаревшие версии `x/image` и `x/text` | После разрешения пользователя: `golang.org/x/image` v0.41.0 → v0.45.0, `golang.org/x/text` v0.37.0 → v0.41.0 (новая косвенная зависимость `golang.org/x/sys` v0.47.0). | `go.mod`, `go.sum` | Все тесты; побайтовое сравнение 28 тестовых кадров | 28 из 28 кадров совпали побайтово; `govulncheck -show verbose`: 0 | — |
| R19 | M | Подтв.: 10 пакетов | FIXED | Устаревшее дерево npm | `npm audit fix` без `--force`. Новые версии: `@modelcontextprotocol/sdk` 1.32.3, `cross-spawn` 7.1.2, `proxy-addr` 2.0.8, `body-parser` 2.4.0, `fast-uri` 3.1.9, `hono` 4.13.27, `ip-address` 10.7.7, `zod` 4.6.7, `@hono/node-server` 2.1.13, `qs` 6.17.2. | `tools/mcp-divoom-lan/package-lock.json` | `npm run check`, `npm run build`, `security-selftest.mjs` | `npm audit`: 0; 35/35; stdio `tools/list` = 18 | `@hono/node-server` сменил мажорную версию (транзитивная зависимость SDK); stdio-транспорт проверен |

## Ревью Codex (gpt-6.3-astra)

После первого круга diff был передан Codex на независимое ревью (только чтение, без сети и устройства). Отчёт содержал 27 замечаний: 12 — соблюдение стандартов, 15 — соответствие требованиям. Все проверены по коду и исправлены. Регрессионные тесты писались против исправленного кода. Для ключевых случаев проверено, что тест падает при откате исправления: группа процессов, проверка остановки после тика, `reset-failed`.

| # | Sev | Замечание | ID аудита | Решение | Тесты |
|---:|---|---|---|---|---|
| S1 | High | Итог зависел от порядка позиций (курсы из `currval`) | D10 | Только курсы `money_detailed` | `TestRatesDoNotDependOnPositionOrder` |
| S2 | High | Секреты в тексте ошибок брокера и в журнале, `journalctl` в Actions | D33, R11 | `APIError` + `safeMessage`, нормализация ключей, белый список строк, без `journalctl` | `TestAPIErrorsWithholdIdentifiers`, `TestBodyLogMasksFreeTextAndIdentifierVariants`, `TestBodyLoggingOffWritesNoBody` |
| S3 | Medium | URL с паролем в ошибке валидации; URL в транспортных ошибках | R09, R11 | Ошибки без URL, userinfo запрещён, `StripURL` во всех клиентах | `TestURLErrorsDoNotEchoTheURL`, `TestErrorsDoNotCarryTheGatewayURL` |
| S4 | Medium | Внуки CLI живут после `Fetch` | D01 | `IsolateProcessGroup` | `TestFetchKillsHelpersItLeavesBehind`, `TestIsolateProcessGroup*` |
| S5 | Medium | Нет общего предела остановки, тик после SIGTERM | D02, D07 | Проверка `ctx` после тика, «on» только в `restoreScreen` при остановке | `TestNoFrameAfterShutdown` |
| S6 | Medium | `sdNotify` без дедлайна | R07 | `SetWriteDeadline` 1 с | `TestNotifyDoesNotBlockOnAFullSocket` |
| S7 | Medium | `TimeoutStartSec=150` меньше 4 таймаутов устройства | R07 | Бюджет готовности 90 с со статусом degraded; комментарий юнита исправлен | `TestReadinessHasABudget` |
| S8 | Medium | Откат не подтверждается, обрывается вместе с SSH | R07 | `remote-swap.sh`: `setsid`, `clock.good`, `reset-failed`, повторная проверка, статус-файл | `deploy/test-remote-swap.sh` |
| S9 | Medium | Скрипт токена следит за другим профилем | R13 | Профиль из `CLAUDE_CONFIG_DIR`, несовпадение — выход до CLI | сценарии со скриптом |
| S10 | Medium | MCP патчит после слабого предварительного чтения | R17 | Нужен объект, `ReturnCode 0` и непустой `ItemList` | self-test `patch2`, `patch3` |
| S11 | Medium | MCP пропускает неполный `SetAmbientLight` | R17 | Все пять полей обязательны | self-test `ambient`, `ambient2` |
| S12 | Low | `MAX_SLEEP=0` крутит цикл | R13 | Проверка чисел до цикла | сценарии со скриптом |
| Spec1 | High | Выключенный экран не включается после перезапуска | D02 | Признак в каталоге состояния | `TestScreenMarkerSurvivesRestart` |
| Spec2 | High | Сумма и валюта из разных блоков | D11 | Пара из одного блока | `TestTotalKeepsItsOwnCurrency` |
| Spec3 | Medium | Ручная сумма даёт ложный 0 | D11 | Бонусные в сумме, оба блока обязательны | `TestHandSumCountsBonusSharesAndNeedsBothBlocks` |
| Spec4 | Medium | `--push` сообщает успех без перерисовки | D03, D30, R06 | Ресинхронизация до успешного чтения; `ErrRedrawUnconfirmed` при нечитаемом экране | `TestUnreadableScreenIsAskedAgain`, `TestPushOnce` |
| Spec5 | Medium | Планировщик пропускает 22:30 | R02 | `followSchedule`, `deviceCtx` | `TestFollowScheduleNeverSkipsAPointItOverran`, `TestDeviceCtxEndsAtTheNextPoint` |
| Spec6 | Medium | 401 с битым телом не вызывает повторный вход | D13 | Статус до тела | `TestUnauthorizedWithBrokenBodyStillRelogs` |
| Spec7 | Medium | Серия входов после отказа | D14 | Общая ошибка входа на 1 мин | `TestFailedLoginIsSharedByWaitersAndTheQuoteBatch`, `TestCancelledLoginIsNotShared` |
| Spec8 | Medium | Неизвестный процент как 0.00% | D16, D18 | `PctMissing`/`AbsMissing`, `deltaChip` | `TestMissingPercentIsNotAFlatDay`, `TestDeltaChipNeverInventsAFlatDay`, `TestDeltaWithMissingParts` |
| Spec9 | Medium | Вложенная ошибка котировки как успех | D17 | Проверка `result` и `info` | `TestQuoteErrorInNestedBlockRejectsTheQuote` |
| Spec10 | Medium | 24 ч не для всех блоков | D19, D20 | Новости и AI в снимке; цитата — исключение | `TestDayOldNewsAndUsageAreHidden` |
| Spec11 | Medium | Пустая панель Codex при 5-часовом окне | D25 | `codexSlot` | `TestCodexSlotShowsTheWindowItHas` |
| Spec12 | Low | Только `DIVOOM_CLOCK_ID_B` создаёт лишние циферблаты | R06 | Ошибка конфигурации | `TestLoadClockIDPairs` |
| Spec13 | Low | Не у каждого инструмента есть карточка | D19 | Карточки при полном отказе; лимит 4 ETF / 3 пары | `TestMarketCardsExistWhenTheFirstRoundFails`, `TestLoadMarketsCapacity` |
| Spec14 | Low | `--ambient on` может повторить эффект | D09 | Чтение текущего эффекта | `TestAmbientExitStatus/on_never_repeats_the_effect_already_lit` |
| Spec15 | Low | `task audit` переписывает файлы и не повторяет CI | D37 | `fmt:check`, `build:static`, `deploy:test`, закреплённый govulncheck | `task fmt:check build:static tidy:check deploy:test` |

Первая версия этого отчёта содержала утверждения, которые ревью опровергло:

- «при следующем запуске on повторится» — механизма не было;
- D10 и D11 без оговорок;
- «данные старше 24 ч скрываются» для всех блоков;
- эквивалентность `task audit` и CI.

Они исправлены вместе с кодом.

## ohmygo: до и после

| Проверка | До | После |
|---|---|---|
| `ohmygo audit --json` (корень) | score 70, 15 предупреждений, 38 файлов | score 100, 0, 50 файлов |
| `ohmygo audit --json --cwd cmd` | score 100, 0, 1 файл | score 100, 0, 2 файла |
| `ohmygo audit --json --cwd internal` | — | score 100, 0, 50 файлов |
| `ohmygo gate --strict --json` | exit 2: audit fail | exit 0: audit, fmt, vet, lint, test (race, shuffle), vuln, tidy — pass |
| `ohmygo doctor` | — | go, gofmt, golangci-lint, govulncheck, goimports — ok. Предупреждения `NO_GOLANGCI_CONFIG` и `NO_OHMYGO_CONFIG` |

Корневой аудит по-прежнему не видит `cmd/clock`: правило `/clock` в `.gitignore` относится к бинарю в корне, но ohmygo применяет его и к `cmd/clock`. Поэтому каталог проверен отдельно (`--cwd cmd`).

Предупреждения doctor о конфигурациях не исправлялись: `ohmygo init --apply` сгенерировал бы собственные CI-файлы поверх существующих. golangci-lint работает с линтерами по умолчанию, 0 замечаний.

### Разбор 15 исходных предупреждений

| # | Код | Место в исходной ревизии | Решение | Где сейчас |
|---:|---|---|---|---|
| 1 | BLANK_ERROR_DROP | `internal/claudeusage/oauth.go:212` | Реальный дефект D24: ошибка чтения тела обрабатывается, токен без полного ответа не пишется | `oauth.go:239` |
| 2 | BLANK_ERROR_DROP | `internal/freedom/parse.go:380` | Реальный дефект D17: ошибка декодирования котировки возвращается | `parse.go:695` |
| 3 | BLANK_ERROR_DROP | `internal/claudeusage/claudeusage.go:178` | Закрытие тела — внутри `hardening.ReadBody`. Ошибка ограниченного дочитывания пишется в debug с обоснованием в комментарии: тело не используется, сбой стоит только повторного использования соединения | `claudeusage.go:207-211` |
| 4 | BLANK_ERROR_DROP | `internal/claudeusage/oauth.go:211` | `defer resp.Body.Close()` заменён на `ReadBody`: ошибка закрытия возвращается, если чтение прошло успешно | `hardening.go:75` |
| 5 | BLANK_ERROR_DROP | `internal/divoom/divoom.go:348` | То же, через `ReadBody` | `divoom.go:485` |
| 6 | BLANK_ERROR_DROP | `internal/favqs/favqs.go:124` | То же | `favqs.go:136` |
| 7 | BLANK_ERROR_DROP | `internal/freedom/freedom.go:157` | То же; статус ответа теперь проверяется до результата чтения (D13) | `freedom.go:226` |
| 8 | BLANK_ERROR_DROP | `internal/weather/weather.go:100` | То же | `weather.go:109` |
| 9 | BLANK_ERROR_DROP | `internal/claudeusage/oauth.go:339` | Запись перенесена в `WriteFileAtomic`. Ошибки Close после сбоя объединяются с первичной через `errors.Join` | `hardening.go:169-215` |
| 10 | BLANK_ERROR_DROP | `internal/claudeusage/oauth.go:343` | То же | `hardening.go:169-215` |
| 11–13 | BLANK_ERROR_DROP | `internal/render/render.go:179-181` | `parseHex` проверяет `ParseUint`; тест проверяет все цвета темы | `render.go:252`, `TestThemeColoursParse` |
| 14 | ANY_DENSITY | `internal/divoom/divoom.go:1` (14) | Стабильные команды протокола типизированы; совместимость на проводе подтверждена golden-тестом. `meta any` в `buildMultipart` оставлен на границе: там принимаются разные типизированные структуры | `divoom.go:85`, `:520`; `TestWireFormatUnchanged` |
| 15 | ANY_DENSITY | `internal/freedom/freedom.go:1` (10) | Запросы типизированы (`params` по командам). Динамический JSON оставлен только в `redactBody`, где разбирается произвольное тело ответа | `freedom.go:560`; `TestUserIDParamMarshal` |

Новых пустых присваиваний ошибок в production-коде нет: `syncSlot` сам логирует сбой и не возвращает ошибку, а ошибка добивания группы процессов возвращается из `Fetch`.

## Покрытие: до и после

`go test -count=1 -coverprofile=… ./...`, `go tool cover -func`.

| Пакет | До | После |
|---|---:|---:|
| `cmd/clock` | 0,0% | 83,7% |
| `internal/app` | 62,9% | 94,0% |
| `internal/antigravityusage` | 97,2% | 95,8% |
| `internal/claudeusage` | 73,2% | 83,4% |
| `internal/codexusage` | 81,7% | 89,3% |
| `internal/config` | 91,9% | 96,8% |
| `internal/divoom` | 68,9% | 90,1% |
| `internal/favqs` | 74,1% | 92,9% |
| `internal/freedom` | 70,5% | 93,6% |
| `internal/hardening` | — (нет пакета) | 86,0% |
| `internal/model` | 25,0% | 97,7% |
| `internal/render` | 91,4% | 94,6% |
| `internal/weather` | 77,8% | 91,7% |
| **Всего** | **73,5%** | **92,1%** |

Покрыты:

- `App.Run`, `refreshAll`, `startFetchers`, `periodic`;
- graceful shutdown и бюджет готовности;
- `PatchDialBg` (реальный multipart на `httptest`);
- повторный вход Tradernet, `Portfolio`, `News`;
- разбор аргументов CLI с кодами выхода;
- недоступность каждого источника;
- добивание помощников CLI.

`antigravityusage` немного потерял в покрытии: новая ветка ошибки добивания группы срабатывает только при отказе ядра в `kill`.

О порядке «сначала тест, потом исправление». В первом круге регрессионные тесты писались вместе с исправлениями и опираются на новые сигнатуры (типизированный `Device`, `LoadFrom`, `run()`). Поэтому большинство из них не компилируется на исходной ревизии и не прогонялось против неё. Сами дефекты подтверждались воспроизведениями из аудита и чтением кода. Во втором круге для части тестов падение на неисправленном коде проверено прямо (см. «Ревью Codex»). Измерения «до» сделаны на копии HEAD (`git archive`).

## Производительность и аллокации

AMD Ryzen 7 7800X3D, Linux amd64, Go 1.27.5, `-benchmem`. Данные синтетические (`SampleSnapshot`), время включает кодирование JPEG.

| Бенчмарк | До: время / байт / аллокаций | После: время / байт / аллокаций | JPEG, байт (после) |
|---|---|---|---:|
| Render/portfolio | 129 мс / 18,28 МБ / 3 072 749 | 61–69 мс / 9,3–10,6 МБ / 0,88–1,1 млн | 109 326 |
| Render/markets | 122 мс / 18,39 МБ / 3 041 584 | 60 мс / 9,40 МБ / 845 278 | 109 391 |
| Render/info | 120 мс / 17,32 МБ / 2 953 241 | 57 мс / 7,98 МБ / 763 883 | 99 215 |
| Render/ai | 125 мс / 18,53 МБ / 3 176 822 | 62 мс / 9,15 МБ / 980 586 | 98 615 |
| Fit/latin-2048 | 158 мс / 2,27 МБ / 6 075 | 27–33 мкс / 2,4–3,2 КБ / 9 | — |
| Fit/cyrillic-2048 | 143 мс / 4,51 МБ / 6 103 | 26–29 мкс / 2,8 КБ / 9 | — |
| Fit/latin-256 | 2,4 мс / 38,9 КБ / 695 | 45–54 мкс / 2,4 КБ / 9 | — |
| BuildMultipart (110 КБ) | 9,5 мкс / 115 270 Б / 17 | 2,9 мкс / 34 050 Б / 15 (`-benchtime=2000x`) | — |

- Первый кадр после старта дороже (до ~90 мс): он один раз строит фон. Поэтому при 3 итерациях портфель показывает до 82 мс.
- После второго круга бенчмарки повторены: изменений сверх разброса нет.
- Все страницы укладываются в цель 110 КиБ при пределе 500 КиБ.
- После обновления `x/image` все 28 синтетических кадров побайтово совпали с кадрами до обновления.

## Race detector

- `go test -count=1 -race -shuffle=on ./...` — три прогона подряд после второго круга, все 13 пакетов ok.
- `ohmygo gate --strict` выполнил ещё один race-прогон — pass.
- Новые общие структуры проверены тестами, рассчитанными на параллельный доступ:
  - `store`, `fakeDevice`;
  - семафор входа Tradernet и запомненная ошибка входа;
  - `onceCloser` в codex;
  - `readyOnce` и таймер готовности.

## govulncheck и npm audit

| Проверка | До | После |
|---|---|---|
| `govulncheck ./...` | «No vulnerabilities found»: 0 достижимых; в verbose 7 записей модулей: `x/image` GO-2026-6222, -5066, -5062, -5061, -4961; `x/text` GO-2026-6629, -5970 | 0, в том числе в verbose |
| `npm audit` (`tools/mcp-divoom-lan`) | 10 пакетов: critical `cross-spawn`, `proxy-addr`; high `@modelcontextprotocol/sdk`, `body-parser`, `fast-uri`, `hono`, `ip-address`, `zod`; moderate `@hono/node-server`, `qs` | 0 vulnerabilities |

## Остальные обязательные проверки (итоговый прогон)

| Команда | Результат |
|---|---|
| `gofmt -l .` | пусто |
| `go build ./...`, `go vet ./...` | ok |
| `GOOS=windows go build ./internal/...` | ok (заглушка `procgroup_other.go`) |
| `golangci-lint run ./...` (2.15.0) | 0 issues |
| `go test -count=1 -shuffle=on ./...` | все 13 пакетов ok |
| `go mod verify`, `go mod tidy -diff` | all modules verified, без diff |
| `git diff --check` | чисто |
| `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath` | статический ELF x86-64 |
| `bash -n deploy/*.sh`, `sh deploy/test-remote-swap.sh` | ok, 6 из 6 сценариев |
| `task fmt:check build:static tidy:check deploy:test` | ok |
| YAML (`ci.yml`, `deploy.yml`, `Taskfile.yml`) | разбор ok, yamllint без ошибок |
| `systemd-analyze verify deploy/clock.service` | единственное замечание — нет бинаря `/var/www/clock/current/clock` на этой машине |
| MCP: `npm run check`, `npm run build`, self-test, stdio, `npm audit` | ok, 35/35, 18 инструментов, 0 уязвимостей |

Тесты запускались с `CODEX_USAGE_LIVE=0 ANTIGRAVITY_USAGE_LIVE=0` и без `.env`. После прогонов не осталось процессов, запущенных тестами.

## Оставшиеся проблемы и необходимые действия

1. **D38 (BLOCKED).** Опубликовать ревизию MCP в доступный форк и закоммитить изменения во вложенном репозитории. Сейчас там не закоммичены `src/index.ts`, `scripts/security-selftest.mjs`, `package-lock.json`, `README.md`, `SECURITY.md` и `client-config.example.json`. Затем добавить `.gitmodules` и обновить gitlink в родительском репозитории. Нужно разрешение на commit и push и выбор удалённого репозитория.
2. **D37, R07, R10 (PARTIALLY FIXED).** Проверить новые workflow в GitHub Actions на первом push. Установить эталонный `deploy/clock.service` на сервер — после того как задеплоен бинарь с поддержкой `sd_notify`.
3. **R06 (PARTIALLY FIXED).** Межпроцессной блокировки нет. Разовый `--push` безопасно запускать при остановленном сервисе.
4. **`open_bal` строже, чем раньше.** Строка портфеля без `open_bal` или с некорректным значением раньше скрывалась как бонусная акция, теперь делает портфель устаревшим: последние данные с меткой «УСТАРЕЛО» и ошибка в журнале с именем поля. Выбор сознательный: неподтверждённые данные не показываются. Если Tradernet начнёт отдавать такие строки штатно, правило нужно пересмотреть.
5. **Узкое окно в R12.** CLI не берёт блокировку файла. Встроенный refresh выключен по умолчанию.
6. **Предупреждения `ohmygo doctor`** о `.golangci.yml` и `.ohmygo/project.json` носят рекомендательный характер, на gate не влияют.

## Что важно при развёртывании

1. **Конфигурация стала строже.** Сервис не стартует, если:
   - `DIVOOM_CLOCK_ID` и `DIVOOM_CLOCK_ID_B` совпадают или отрицательны, или задан только `DIVOOM_CLOCK_ID_B`;
   - `FREEDOM_API_URL`, `CLAUDE_API_URL`, `CLAUDE_OAUTH_TOKEN_URL` не https или содержат userinfo;
   - в `FREEDOM_ETF_SYMBOLS` больше 4 символов или в `FREEDOM_FX_SYMBOLS` больше 3 пар;
   - `CLOCK_STATE_DIR` — относительный путь.

   Перед деплоем сверить серверный `clock-env`.
2. **`BRIGHTNESS_SCHEDULE=` и `AMBIENT_SCHEDULE=` с пустым значением отключают расписание.** Раньше пустое значение давало расписание по умолчанию. Проверить серверные файлы окружения.
3. **Юнит systemd.** Порядок такой:
   - сначала деплой нового бинаря;
   - затем перенос изменений `deploy/clock.service`: `Type=notify`, `NotifyAccess=main`, `TimeoutStartSec=150`, `StateDirectory=clock` (`/var/lib/clock`, 0700), `ReadWritePaths` только `~/.codex` и `~/.gemini`;
   - затем `daemon-reload` и restart.

   На сервере юнит генерируется Ansible-шаблоном `roles/clock/templates/clock.service.j2` из репозитория `/data/web/server`. `deploy/clock.service` — только эталон, поэтому правки нужно перенести в шаблон. При `CLAUDE_OAUTH_REFRESH=true` добавить `~/.claude` в `ReadWritePaths`.
4. **`deploy.yml`.** Сначала идёт полный CI с матрицей Go. Затем на сервер загружаются бинарь и `remote-swap.sh`; скрипт запускается в отвязке от SSH, а workflow до 8 минут опрашивает `/var/www/clock/current/.deploy-status`.
   - При первом запуске скрипт записывает работающий сейчас бинарь как `clock.good`, если сервис активен.
   - Нужны `flock` (util-linux) и `sudo -n systemctl restart/reset-failed clock` без пароля.
   - `clock.prev` больше не используется.
5. **`claude-token-refresh.sh`.** Нужны `jq`, `realpath` (coreutils) и исполняемый `CLAUDE_BIN`, иначе юнит завершается с кодом 1 и systemd его перезапускает. `CLAUDE_CREDENTIALS_PATH`, если задан, должен указывать в профиль `CLAUDE_CONFIG_DIR` (по умолчанию `~/.claude`). Скрипт надо переустановить вручную.
6. **При старте с закреплёнными циферблатами** сервис выполняет read-only `GetLocalClockInfo`, чтобы определить показанный циферблат.
7. **MCP.** После обновления пакетов выполнить `npm ci && npm run build` в `tools/mcp-divoom-lan`. Файлы для загрузки класть в `assets/divoom`.
8. **Локально.** `task run`, `task push` и `task preview:live` требуют прав 600 у `.env`. `task audit` больше не форматирует файлы: для форматирования есть `task fmt`.

## Возможные изменения обратной совместимости

- **CLI.**
  - Комбинации флагов, которые раньше молча игнорировались, теперь дают exit 2.
  - `--push` без `--out` больше не пишет `preview.jpg`.
  - `--ambient` возвращает 1 при несовпадении прочитанного состояния.
  - `--push` возвращает 1, если перерисовка невозможна или не подтверждена, в том числе когда активный циферблат не прочитался.
  - `--ambient on` делает на одно чтение больше.
- **Превью** создаётся с правами 0600 (существующий 0644 заменяется).
- **Экран.**
  - В подвале «кадр HH:MM:SS» вместо «обновлено».
  - Появились метки «УСТАРЕЛО» и «нет данных».
  - Заголовок «КУРСЫ ВАЛЮТ», если не все пары рублёвые.
  - Тотал без курса показывается в исходной валюте, а не как EUR; курс берётся только из `money_detailed`.
  - Веса позиций считаются в RUB.
  - Неизвестная дельта — «• —» или абсолютное изменение вместо «0.00%».
  - Новости и лимиты AI старше 24 ч скрываются.
  - Панель Codex показывает 5-часовое окно, если недельного нет.
- **Источники.**
  - Неполные ответы Tradernet, Open-Meteo и favqs, ответы Claude с 401 и 5xx, ответы Codex без известных окон теперь дают ошибку (в хранилище остаются прошлые данные с меткой), а не нули.
  - Неудачный вход в Tradernet повторяется не раньше чем через минуту.
  - Текст ошибок брокера в журнале может быть заменён на `[message withheld]`.
- **Внутренний API** (`internal/`):
  - `divoom.Client.CreateLocalClock` принимает `[]ClockItem`;
  - `config.LoadFrom`; поле `Config.StateDir`;
  - новый `Device.CurrentClockID`; `app.Deps.Ready`;
  - `model.Delta.PctMissing`/`AbsMissing`, `model.MaxDataAge`, `MaxETFs`/`MaxFX`;
  - `freedom.APIError`; `hardening.IsolateProcessGroup`.

  Формат запросов к устройству не изменился (golden-тест).
- **MCP.** `watchface_patch_local` отказывает при слабом предварительном чтении: пустой объект, строковый код, нет `ItemList`. `watchface_raw_command` отказывает при неполном `Channel/SetAmbientLight`.
- **Зависимости.** `x/image` v0.45.0, `x/text` v0.41.0, `x/sys` v0.47.0; MCP: `@modelcontextprotocol/sdk` 1.32.3 и транзитивные пакеты.

## Ручные проверки на реальном устройстве

1. Запустить сервис с закреплённой парой. Убедиться, что страницы меняются каждые `FRAME_INTERVAL`, нативные часы (`disp 4`) остаются поверх, а `SysUpdateTime` растёт.
2. Прервать связь на один-два кадра (например, кратко отключить Wi-Fi прибора). После восстановления страницы должны снова меняться без ручного вмешательства: работает ресинхронизация через `GetLocalClockInfo`, повторяемая до успешного чтения.
3. Проверить восстановление off→on. После `systemctl stop clock` во время восстановления экран должен быть включён. Если связи нет и при остановке, после следующего старта экран должен включиться первым действием (в журнале `a previous run may have left the screen off`).
4. Выполнить `clock --once --push` при остановленном сервисе — страница должна смениться. С одним закреплённым id, стоящим на экране, ожидается exit 1 без мигания.
5. Несколько раз выполнить `clock --ambient on`: эффект каждый раз отличается от предыдущего. Затем `--ambient off`: exit 0, `GetAmbientLight` подтверждает выключение.
6. Проверить расписание яркости в ближайшей точке; пустой `BRIGHTNESS_SCHEDULE=` не должен ничего менять.
7. Проверить размер реальных кадров (журнал `frame shown`, debug): не больше 110 КиБ, прибор принимает патч.
8. С пустыми ID (на тестовом приборе) — создание двух циферблатов и запись их ID в журнал.
9. После установки юнита `Type=notify` команда `systemctl restart clock` возвращается после первого кадра (или через 90 с со статусом degraded), а `systemctl show -p StatusText clock` показывает `ok` или причину сбоя. `/var/lib/clock` создан с правами 0700.
10. Первый деплой через новый workflow: `.deploy-status` = `ok`, появился `clock.good`. Для проверки отката можно временно задеплоить заведомо падающую сборку на тестовой ветке.
11. Визуально проверить четыре страницы на реальных данных: метки устаревания, заголовок курсов, валюта тотала, подпись дельты у валютных пар.
12. MCP: загрузить файл из `assets/divoom` (успех) и файл вне каталога (отказ); `watchface_patch_local` на циферблате без `ItemList` — отказ.

## Ревизия собственного diff

- Весь diff перечитан. Первый круг дополнительно проверил независимый ревьюер Go-изменений, второй — Codex (27 замечаний, все исправлены). Подтверждены:
  - двойной буфер и отсутствие `ReplaceDialBg`;
  - порядок остановки: cancel → `waitWorkers` → `restoreScreen`;
  - потоки данных без гонок (состояние слота трогает только горутина `Run`, состояние подсветки — только её планировщик; `signalReady` защищён `sync.Once`);
  - совместимость JSON с прежней кодировкой;
  - закрытие pipe и процессов в codex и agy, добивание групп процессов;
  - IPv4-транспорт, RUR-символы и частичные пачки котировок Tradernet;
  - маскировка секретов.
- Наблюдения ревьюера первого круга с низкой уверенностью:
  - неточный комментарий «byte for byte» в `oauth.go` исправлен;
  - строгость `open_bal` вынесена в «Оставшиеся проблемы»;
  - заполнение курсов из `currval` удалено во втором круге (S1);
  - пустой SID после неудачного параллельного входа приводит к обрабатываемой ошибке (во втором круге ошибка входа ещё и общая).
- Пользовательские изменения сохранены. `AUDIT_REPORT.md` и `AGENTS.md` не изменялись. История вложенного репозитория MCP не трогалась.
