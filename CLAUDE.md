# CLAUDE.md — проект `clock` (Divoom Times Frame)

Инструкции для будущих сессий Claude Code в этом проекте. Язык общения — русский,
код и комментарии — английский (см. глобальный `~/.claude/CLAUDE.md`).

## Что это за проект

Разработка кастомного **циферблата (watchface / dial)** для устройства
**Divoom Times Frame**, на котором будут показываться:

1. **Финансовая информация из Freedom24** (Tradernet API) — портфель / тикеры / P&L.
2. **Часы** (время, дата, день недели).
3. **Погода** (текущая + прогноз).
4. **Личные финансы из Firefly III** — баланс и расходы месяца, остатки по счетам.
5. **Случайное фото или видео из Immich**.

Референс желаемого вида — встроенная тема **«HUD Finance» (ClockId 218)**, которая
сейчас стоит на устройстве (см. `reference/device-clock-218-hud-finance.json`). Её
финансовые виджеты тянут данные из облака Divoom; наша задача — показывать **свои**
данные из Freedom24, поэтому встроенные финансовые компоненты не подходят напрямую
(см. раздел «Архитектура циферблата»).

## Устройство (факты, проверено)

| Параметр        | Значение                                              |
|-----------------|-------------------------------------------------------|
| Модель          | Divoom Times Frame (`DeviceType: "Frame"`)            |
| IP              | `192.168.178.45` — закреплён в FRITZ!Box (до 2026-11-29 был `.40`, DHCP сменил после простоя) |
| Порт LAN API    | `9000` (HTTP)                                          |
| DeviceId        | `300378939`                                           |
| Логический холст| **800 × 1280** (портрет)                              |
| Шрифтов на устр.| 161 (`reference/device-fonts.json`)                   |
| Текущая тема    | ClockId 218 «HUD Finance» (`NameEn: "HUD Finance"`)   |
| Роутер (шлюз)   | AVM FRITZ!Box 7690 @ `192.168.178.1` (встроенный WireGuard) |

Проверка живости: `ping 192.168.178.45` или `curl` (см. README, раздел «Проверка связи»).

## MCP-сервер `divoom-lan`

- **Репозиторий:** склонирован в `tools/mcp-divoom-lan/` (upstream:
  https://github.com/DivoomDevelop/mcp-divoom-lan). Node.js/TypeScript, собирается в
  `tools/mcp-divoom-lan/dist/index.js`.
- **Зарегистрирован** в `/data/web/clock/.mcp.json` (project scope), env:
  `DIVOOM_DEVICE_HOST=192.168.178.45`, `DIVOOM_DEVICE_PORT=9000`, `DIVOOM_TIMEOUT_MS=45000`.
- **Пересборка после изменений в исходнике:** `cd tools/mcp-divoom-lan && npm run build`.
- Инструменты MCP доступны в новой сессии Claude Code (сервер поднимается при старте
  сессии). В рамках одной уже запущенной сессии новый MCP не подхватывается — нужен
  рестарт сессии.

### Транспорт / протокол LAN API (важно)

Сервер общается с устройством по HTTP:

- **JSON-команды:** `POST http://192.168.178.45:9000/divoom_api`, тело
  `{ "Command": "<Namespace/Action>", "ReturnCode": 0, ... }`. В **запросе** корневой
  `ReturnCode` всегда `0`; в **ответе** `ReturnCode: 0` означает успех, иначе смотри
  `ReturnMessage`.
- **Файловые (multipart) эндпоинты:** `/create_local_clock`, `/patch_local_clock`,
  `/replace_clock_dial_bg`, `/upload`. Первая часть — JSON (`name="json"`,
  `filename="cmd.json"`), вторая — один файл. Каждая часть несёт свой `Content-Length`.
  За один запрос — **ровно один файл**.

### Инструменты MCP (18 шт.)

**Чтение (безопасно):**
- `watchface_get_local` — `Device/GetLocalClockInfo` (текущий или конкретный ClockId).
- `watchface_get_fonts_local` — `Device/GetLocalFontList` (что реально стоит на устройстве).
- `watchface_get_brightness` — `Sys/GetBrightness`.
- `watchface_get_store_market_list` — `Device/GetStoreClockMarketList`.
- `watchface_protocol_quick_reference` — сводка правил протокола.

**Управление (видимый эффект — подтверждать у пользователя):**
- `watchface_set_clock_select` — `Channel/SetClockSelectId` (переключить активный циферблат).
- `watchface_set_brightness` — `Channel/SetBrightness` (0–100).
- `watchface_onoff_screen` — `Channel/OnOffScreen` (1=вкл, 0=выкл).

**Запись/ассеты (осторожно, меняет данные на устройстве):**
- `watchface_patch_local` — `Device/PatchLocalClockInfo`. Точечные правки полей через
  `itemPatchList` (по индексу) или `itemPatchByRoleList` (по роли). С `dialAssetsPath`
  переключается в multipart и заливает фон/бандл.
- `watchface_replace_dial_bg_file` — заменить **только** кэш фоновой картинки (не меняет
  `DeviceImageUrl` в cfg). JPEG/WebP, ≤ 500 KiB, рекоменд. 800×1280.
- `watchface_create_local_clock` — создать новый локальный циферблат (фон + ItemList).
- `watchface_upload_file` — `POST /upload` произвольного файла.
- `watchface_reset_local_then_cloud` — `Device/ResetLocalClockFromServer`,
  **деструктивно** (удаляет локальные файлы перед обновлением из облака).
- `watchface_raw_command` — произвольный `Command` на `/divoom_api`.

**Каталоги-помощники (локальные, без сети):**
- `watchface_disp_catalog` — каталог `disp` id (194 записи).
- `watchface_font_catalog` — подбор `font` id под сценарий (digits / cjk / latin / …).
- `watchface_template_search` — ~20 готовых скелетов циферблатов.
- `watchface_layout_suggest` — медианная геометрия (size/x/y/w/h) для конкретного `disp`.

### MCP-ресурсы (9 шт.)

`divoom://guide/quick-reference`, `divoom://skill/watchface-customization`,
`divoom://font/catalog`, `divoom://font/guide`, `divoom://disp/catalog`,
`divoom://watchface/schema`, `divoom://watchface/example-minimal`,
`divoom://guide/ai-watchface`, `divoom://templates/curated`.

### Боковая RGB-подсветка (ambient light) — вкл/выкл по LAN (найдено 2026-08-09)

У корпуса Times Frame сбоку есть вертикальная цветная светодиодная линия. **В приложении
Divoom настройки для неё нет** (пользователь проверил) — управлять можно только по LAN API.
В документации Divoom команд тоже нет, но **прошивка Frame их знает** (найдено перебором,
проверено вживую):

```bash
# прочитать состояние
curl -s -X POST http://192.168.178.45:9000/divoom_api \
  -H 'Content-Type: application/json; charset=UTF-8' \
  -d '{"Command":"Channel/GetAmbientLight","ReturnCode":0}'
# → {"Brightness":100,"ColorCycle":0,"EqOnOff":0,"Color":"#ffffff","SelectEffect":1, …}

# ВЫКЛЮЧИТЬ
curl -s -X POST http://192.168.178.45:9000/divoom_api \
  -H 'Content-Type: application/json; charset=UTF-8' \
  -d '{"Command":"Channel/SetAmbientLight","ReturnCode":0,"Brightness":0,"ColorCycle":0,"EqOnOff":0,"Color":"#000000","SelectEffect":0}'

# ВКЛЮЧИТЬ — текущий пресет пользователя: белый, вся линия плавно разгорается и гаснет
curl -s -X POST http://192.168.178.45:9000/divoom_api \
  -H 'Content-Type: application/json; charset=UTF-8' \
  -d '{"Command":"Channel/SetAmbientLight","ReturnCode":0,"Brightness":100,"ColorCycle":0,"EqOnOff":0,"Color":"#ffffff","SelectEffect":6}'
```

- Поля: `Brightness` 0–100 (0 = панель погашена), `Color` `#rrggbb` (статичный цвет),
  `ColorCycle` 1 = перелив по спектру (тогда `Color` — лишь базовый; работает в паре с любым
  `SelectEffect`), `EqOnOff` 1 = **реакция на звук** — панель дёргается в такт (проверено),
  `SelectEffect` — режим свечения.
- **`SelectEffect` — все значения выверены визуально (2026-08-09), валидный диапазон `0..7`:**

  | id | что делает |
  |----|------------|
  | `0` | горит **только нижняя часть** линии, статично (при любой `Brightness`, в т.ч. 100) |
  | `1` | вся линия целиком, статично |
  | `2` | волна: свет плавно бежит снизу вверх |
  | `3` | плавное мерцание («дыхание») |
  | `4` | мерцание, заметно активнее чем `3` |
  | `5` | маленький бегунок сверху вниз |
  | `6` | вся линия плавно разгорается и плавно гаснет — **текущий выбор пользователя** |
  | `7` | вся линия статично, без анимаций (визуально дубль `1`) |

  ⚠️ Значение **вне диапазона молча схлопывается в `0`**: на `SelectEffect:8` устройство
  записало `0` (видно в `GetAmbientLight`) — то есть панель уйдёт в «горит только низ».
  Всегда перечитывать состояние после записи, если значение вычисляемое.
- Записанное состояние **сохраняется** и читается обратно через `GetAmbientLight`.
- ⚠️ **`Channel/SetAmbientLight` без полей обнуляет всю структуру** (так исходные заводские
  настройки подсветки и были затёрты при разведке). Всегда слать полный набор полей.
- **Как искать другие недокументированные команды Frame:** отправить `{"Command":"Ns/Action",
  "ReturnCode":0}` на `/divoom_api` — неизвестная команда отвечает `ReturnCode 1 /
  "Only accept JSON parameters"`, известная — `ReturnCode 0`. Осторожно: у распознанной
  Set-команды побочный эффект применится сразу (см. предыдущий пункт), так что перебирать
  безопасно только `Get*`.
- ⚠️ Исходные заводские значения подсветки **утрачены** (затёрты пустым Set при разведке) и
  восстановить их из приложения нельзя — там настройки нет. Текущий эталон «включено» —
  пресет выше (`SelectEffect:6`, белый, 100 %).
- **Расписание — СДЕЛАНО (2026-08-10):** подсветкой рулит сам Go-сервис (`internal/app/ambient.go`),
  тем же паттерном, что `BRIGHTNESS_SCHEDULE` (goroutine спит до точки, без cron'а). Дефолт:
  `AMBIENT_SCHEDULE=07:00=on,22:30=off` в `CLOCK_TZ`. **Каждое включение — свой случайный вид**
  (эффект из `AMBIENT_EFFECTS`, цвет из `AMBIENT_COLORS`, с шансом `AMBIENT_COLOR_CYCLE_CHANCE`
  вместо цвета — перелив по спектру), эффект прошлого дня не повторяется. Яркость — 70 %
  (`AMBIENT_BRIGHTNESS`, выбрано пользователем 2026-08-10). `EqOnOff` всегда 0.
  При старте сервис читает `GetAmbientLight` и, если состояние расходится с расписанием
  (сервис лежал в момент переключения), доводит его; совпало — не трогает (не перерисовывает вид).
  После записи всегда `GetAmbientLight` + сверка (`AmbientLight.SameAs`) — из-за схлопывания
  `SelectEffect` в `0`. Ручная проверка без ожидания точки: `clock --ambient on|off` (`on` читает
  текущий эффект и не повторяет его). Расписания (подсветка и яркость, `app.followSchedule`)
  отсчитывают следующую точку от времени предыдущей, а не от часов после записи: операция,
  пережившая границу (старт в 22:29:55), не пропускает 22:30 — точка применяется сразу.

## Шпаргалка по `disp` id (для нашего дизайна)

Полный каталог: `tools/mcp-divoom-lan/resources/disp-catalog.json` или инструмент
`watchface_disp_catalog`. Самое нужное:

**Часы / дата:**
- `4` HOUR_MIN, `5` HOUR_MIN_SEC, `242` HOUR_MIN_COLOR (раздельный цвет час/двоеточие/мин)
- `406–409` поразрядные цифры часов/минут (для крупных «ламповых» часов)
- `6` ENG_WEEK, `37` ENG_WEEK_THREE, `153` YEAR_MON_DAY, `193` MONTH_DAY_YEAR,
  `241` CALENDAR_DATES (сетка календаря), `36` MON_YEAR

**Погода:**
- `54` WEATHER_WORD, `55/63/64` WEATHER_GIF (иконки), `240/260` WebP-погода
- `32/254/339` TEMP_DIGIT (температура), `96/97` TODAY_MAX/MIN_TEMP,
  `157` LOWEST_TO_HIGHEST_TEMP («12C-23C»)
- `82–95` многодневный прогноз (завтра / послезавтра / +3 / +4: погода и темпы)
- `149` влажность, `204` восход/закат

**Произвольный текст (КЛЮЧЕВОЕ для Freedom24):**
- `154` NET_TEXT_MESSAGE — «пользовательские сетевые данные» (поле UserMessage в Config)
- `155` USER_TEXT_MESSAGE — «пользовательские данные»
- `49` TEXT_MESSAGE, `56` MUL_TEXT_MESSAGE (многострочный)

**Финансовые компоненты HUD-темы (НЕ кормятся нашими данными):**
- `261` DIAL_COMPONENT_START + `262–270` — суб-циферблаты, тянут данные из облака Divoom.
- Сетевые картинки-спектры: `13/125/126/173/174/175` (NET*_PIC).

**Шрифты на устройстве (примеры id):** `24` = «DS Digital» (цифры/часы), `6` = «Career»
(использует HUD-тема), `26` = «SourceHanSans» (CJK). Перед фиксацией шрифта сверяйся с
`watchface_get_fonts_local` — список на устройстве является подмножеством каталога.

## Архитектура циферблата (результаты спайка 2026-06-07)

Два жёстких факта определяют архитектуру:

1. **Встроенные финансовые виджеты HUD-темы берут данные из облака Divoom** — это
   суб-циферблаты (`Config: SubClockId_N=<id>`), не наши слоты. Свои данные Freedom24
   в них не влить.
2. **Pull-модель НЕ работает на Times Frame (проверено 3 независимыми тестами).**
   Локальный HTTP-сервер с логом, устройство переводилось на наш URL разными способами —
   **ни одного запроса** от `192.168.178.40` (firewall off, сокет `0.0.0.0`, маршрут
   прямой; причина не в сети):
   - **NET_PIC `image_addr` = `http://<lan>/x.gif`** → нет фетча даже после
     `Channel/SetClockSelectId`. Сетевые картинки (`group1/M00/...`) идут через файл-сервер
     Divoom.
   - **`Draw/SendHttpItemList`** (механизм Times Gate из проекта `Firemoon777/divoom-timegate-bg3`,
     где часы опрашивают `TextString`-URL и читают `{"DispData":...}`) → на Frame
     **недоступен**: порт `80/post` закрыт, `9000/post` → 404, на `9000/divoom_api`
     команда отбивается `"Only accept JSON parameters"`. У Frame нет Pixoo-движка.
   - **Watchface-элемент `disp 154` (NET_TEXT_MESSAGE) с `TextString`+`update_time`** в
     `Device/CreateLocalClock` → циферблат создаётся (`ClockId 60000`), переключается,
     но URL **не опрашивается**.

   Вывод: **Times Frame ≠ Times Gate.** Network-виджеты Frame (RSS, финансы, погода)
   настраиваются через приложение/облако Divoom и тянутся инфраструктурой Divoom; задать
   свой URL по LAN-API нельзя. Единственная непроверенная лазейка для pull — настроить
   «network text/RSS» виджет на наш URL **через мобильное приложение Divoom** (если оно
   пускает произвольные URL); это вне нашего кода и, вероятно, всё равно через облако Divoom.

**Следствие:** надёжный, управляемый нами способ показать свои данные (Freedom24, RSS habr,
курсы, цитата, погода) — **рендерить картинку 800×1280 и ПУШить её на устройство по LAN**
(`/replace_clock_dial_bg`, `/create_local_clock`, `/patch_local_clock` — все проверены,
`ReturnCode 0`). Нативный слой часов (`disp 4/242`) можно класть поверх, чтобы время шло
само между пушами. Вид — богатый (как на фото).

### Анимация и живые часы (проверено на устройстве 2026-06-07)

- **Анимация ДА — но только элементом, не фоном.** Animated WebP, залитый как **фон**
  (`DialAssets:"image"`), показывается **одним кадром** (статикой). Тот же animated WebP
  как **элемент** — слот **NET_PIC (`disp 13`)** с `image_addr`/`bundle_image` на webp-лист
  внутри `clock_bg.tar.gz` (`DialAssets:"bundle"`) — **анимируется** (подтверждено визуально).
  Полноэкранный анимированный элемент `0,0,800,1280` поверх статичного `clock_bg.jpg` =
  анимированный циферблат.
- **GIF при заливке отклоняется** валидатором (фон — JPEG/WebP; элементы бандла —
  JPEG/WebP/PNG). Любой GIF → animated WebP: `ffmpeg -i in.gif -loop 0 out.webp` или
  `convert in.gif out.webp`. Размер фона ≤ 500 KiB; лист бандла валиден по магии формата.
- **Живые часы — нативным слоем.** Кладём элемент `disp 4` (HOUR_MIN) поверх (`hier:2`,
  `transp:100`, шрифт напр. `24` = DS Digital). Прибор сам рисует текущее время и обновляет
  его между нашими пушами картинки — перезаливать ради времени не нужно. (Таймзона/синхро
  времени настраивается в приложении Divoom.)
- **Рабочий рецепт сборки циферблата:** `clock_bg.tar.gz` (USTAR+gzip) = `clock_bg.jpg`
  (статичный фон с данными Freedom24/погода/RSS/курсы/цитата) + `anim.webp` (анимированный
  декор-элемент, если нужен) → `watchface_create_local_clock` с `DialAssets:"bundle"` и
  `ItemList` [NET_PIC-элемент(ы) + `disp 4` часы] → `watchface_set_clock_select` на новый
  `ClockId`. Геометрия в холсте 800×1280; `alig` 3/4/5; `hier` 0/1/2.

> Тестовые локальные циферблаты на устройстве: `ClockId 60000` «SPIKE NetText»,
> `60001` «SPIKE Anim+Clock», `60002` «SPIKE ElemAnim» — удалить в приложении Divoom
> (или перезапишутся будущими локальными циферблатами).

### Принятая топология (РЕШЕНО): Contabo + WireGuard через FRITZ!Box

Устройство `192.168.178.45` доступно только в домашней сети; Contabo из интернета до него
не дотянется напрямую, а домашний ПК не всегда включён. Решение — использовать **роутер
(он всегда включён)**:

- **Роутер:** AVM **FRITZ!Box 7690** (шлюз `192.168.178.1`, FRITZ!OS 8.x) — имеет
  **встроенный WireGuard**.
- **Contabo (всегда онлайн):** Go-сервис делает ВСЁ — Freedom24 (read-only) + погода +
  RSS Habr + курсы + цитата → рендер картинки 800×1280 → пуш на устройство.
- **WireGuard-туннель Contabo ↔ FRITZ!Box 7690:** даёт Contabo доступ в домашнюю LAN,
  и Go-сервис пушит картинку прямо на `192.168.178.45:9000` через туннель.
- Плюсы: ничего не торчит в открытый интернет (шифрованный туннель), нового железа не
  нужно, ПК может быть выключен, обновления 24/7. Всё на Contabo, как и хотел пользователь.
- Топология туннеля: вероятно немецкий канал за CGNAT/DS-Lite → удобнее **FRITZ!Box как
  WireGuard-клиент, Contabo как сервер** (FRITZ!Box инициирует исходящее к публичному IP
  Contabo; Contabo маршрутит обратно в `192.168.178.0/24`). Точные шаги WireGuard +
  деплой Go-сервиса оформляются отдельным промптом для отдельного проекта на Contabo.
- **План Б** (если не хочется настраивать VPN на роутере): дешёвый always-on узел дома
  (Raspberry Pi ~€30) как пушер. С FRITZ!Box не требуется.

Рендерер (сборка картинки) + пуш нужны в любом случае — их пишем первыми и сначала
гоняем с этой машины (она сейчас включена), затем код 1-в-1 переезжает на Contabo.

## Go-сервис: скиллы, правила разработки и деплой

Рендерер картинки 800×1280 + пушер на устройство пишется на **Go**. Минимальная версия —
Go 1.25.12 (содержит security-fixes стандартной библиотеки); локально установлен `task`
(go-task) 3.51.1.

### Подключённые Go-скиллы (правила для кода проекта)

В `.claude/skills/` (симлинки на `.agents/skills/`, лок-файл `skills-lock.json`) лежат
**12 Go-скиллов**. Это правила, которым ДОЛЖЕН следовать код. Вызывай нужный скилл при работе
над соответствующей задачей.

| Скилл | О чём |
|-------|-------|
| `golang-project-layout` | структура (cmd/internal/pkg), 12-factor, имя модуля |
| `golang-design-patterns` | functional options, конструкторы, ресурсы, graceful shutdown, resilience |
| `golang-code-style` | стиль: ранний return, объявления переменных, длина строк, switch |
| `golang-error-handling` | оборачивание `%w`, `errors.Is/As`, single-handling rule, `slog` |
| `golang-testing` | table-driven тесты, subtests, бенчмарки, fuzzing, покрытие |
| `golang-modernize` | идиомы Go 1.21–1.26, миграция deprecated API |
| `golang-popular-libraries` | подбор библиотек (сначала stdlib) |
| `golang-documentation` | godoc-комментарии, README, CHANGELOG |
| `golang-continuous-integration` | GitHub Actions: test / lint / SAST / release |
| `golang-troubleshooting` | методология отладки, pprof, race, delve |
| `golang-patterns`, `golang-pro` | сводные идиомы (concurrency, интерфейсы, generics) |

Источники: `samber/cc-skills-golang` (10 шт.) + `affaan-m/everything-claude-code`,
`jeffallan/claude-skills`.

### Ключевые правила (выжимка — соблюдать всегда)

- **Архитектуру согласовать с пользователем** перед структурированием; не over-engineer'ить
  (маленькому сервису не нужны слои абстракций). 12-factor: конфиг из ENV, логи в stdout,
  stateless, graceful shutdown.
- **Layout:** `main` — только в `cmd/<name>/` (parse flags → wire deps → `Run()`); логика в
  `internal/`. Имя модуля = URL репозитория, lowercase, дефисы.
- **Конструкторы:** functional options (`WithX(...) Option`); без `init()` и мутабельных
  глобалов; зависимости инжектить (accept interfaces, return structs).
- **Ошибки:** всегда проверять; оборачивать `fmt.Errorf("ctx: %w", err)`; строки lowercase
  без пунктуации; `errors.Is/As`; правило одного обработчика — **либо** логировать, **либо**
  возвращать (не оба); `panic` — только на невозможных инвариантах, не на ожидаемых ошибках.
- **Контекст и лимиты:** `context.Context` первым параметром; таймаут на КАЖДЫЙ внешний вызов
  (Freedom24, погода, RSS, пуш на устройство); ретраи проверяют `ctx.Err()`.
- **Логирование:** структурный `slog`, не `fmt.Println` / `log.Printf`.
- **Тесты:** table-driven + subtests, `go test -race -shuffle=on`; покрытие 80%+ (крит. логика
  100%); HTTP — через `httptest`. TDD приветствуется.
- **Стиль:** ранний return, без лишнего `else`, `switch` вместо if-else цепочек, ≤4 параметра
  (иначе options-struct), `gofmt -s`.

### Инструменты (ставить локально по мере надобности)

- `golangci-lint` v2.6+ (с линтером `modernize`):
  `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest`
- `govulncheck`: `go install golang.org/x/vuln/cmd/govulncheck@latest`
- опц.: `dlv` (отладка), `air` (live-reload). Конфиг линтера — `.golangci.yml` в корне.

### Сервер деплоя — Contabo VDS (проверено 2026-06-07)

`ssh sergeyem.ru` → пользователь `sergey` (passwordless sudo). Сводка для контекста:

| Параметр | Значение |
|----------|----------|
| Хост | `vds01`, IP `79.143.176.198`, домен `sergeyem.ru` |
| ОС / железо | Ubuntu 24.04.4 LTS, KVM/QEMU, 4 vCPU, 7.8 GB RAM, 145 GB (free ~117), без swap |
| Веб-стек | nginx (active), PHP 8.5 + Laravel Octane (RoadRunner), MySQL, Redis |
| **Go** | **1.26.4** в `/usr/local/go` (official tarball; PATH через `/etc/profile.d/go.sh`, `GOPATH=~/go`). Обновление: скачать новый tarball с go.dev → проверить sha256 → `sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf <tarball>` |
| Docker / task | отсутствуют |
| WireGuard | **НЕ настроен** (нет `/etc/wireguard`) — нужен для доступа к Divoom `192.168.178.45` через FRITZ!Box (см. топологию выше) |
| Управление | **Ansible** (конфиги помечены `# Ansible managed`; плейбуки лежат вне сервера → ручные правки конфигов могут быть перезатёрты) |

**Конвенция деплоя сайтов (повторить для clock-сервиса):**
- Релизы: `/var/www/<site>/current` + персистентный `/var/www/<site>/shared`, владелец
  `site_<name>:site_<name>`.
- systemd-юнит `/etc/systemd/system/<name>.service`: выделенный `User=`/`Group=site_<name>`,
  `WorkingDirectory=.../current`, hardening (`NoNewPrivileges`, `ProtectSystem=strict`,
  `ReadWritePaths=...`), `Restart=always`, логи в journald / `/var/log/...`.
- nginx (если нужен HTTP) — `/etc/nginx/sites-available/<site>.conf` → симлинк в
  `sites-enabled`, TLS через certbot (webroot `/var/www/letsencrypt`), snippets
  `security-headers.conf` / `deny-internal.conf`.

> Для clock-сервиса инфра (site-пользователь, systemd-юнит, WireGuard-туннель) **ещё не
> заведена** — отдельный шаг. Сервис — фоновый демон (пуш картинки на устройство), HTTP-сайт
> ему, скорее всего, не нужен. Рекомендуемый деплой: собрать статический бинарь
> (`CGO_ENABLED=0`, `task build:linux`) → доставить → запустить под systemd.

### Taskfile

Команды собраны в `Taskfile.yml` (go-task). `task` без аргументов — список всех команд.
- **Сервер:** `task ssh` (интерактивный вход), `task ssh:run -- "<cmd>"`, `task logs`.
- **Go-loop:** `build`, `run`, `test`, `test:race`, `test:cover`, `cover:html`, `bench`,
  `fmt`, `vet`, `lint`, `vuln`, `tidy`, `audit` (полный гейт).
- **Деплой:** `build:linux`, `deploy` (пока заливает в `/tmp`, install ждёт инфры).

## Источники данных

- **Freedom24 / Tradernet API** — REST/WebSocket/FIX. Доки:
  https://freedom24.com/tradernet-api . Есть Python SDK и community PHP SDK
  (`MasyaSmv/freedom-broker-api`).
  - **Только читает, НИКОГДА не торгует.** Код шлёт исключительно read-команды
    (`getUserPositions`, `getStockQuotesJson`, `getMarketReviews`) и не отправляет торговых
    приказов.
  - **Авторизация — ТОЛЬКО официальная пара ключей API (РЕШЕНО 2026-12-21, по требованию
    пользователя):** `TRADENET_PUBLIC_KEY` + `TRADENET_PRIVATE_KEY` (ключи генерируются в
    Freedom24 → tradernet-api → «API key»). Логина/пароля/сессии/`viewOnlyMode` больше нет —
    `authByLogin`, SID, cookie-jar, повторный логин, `FREEDOM_LOGIN`/`FREEDOM_PASSWORD`/
    `FREEDOM_USER_ID`/`FREEDOM_VIEW_ONLY` удалены (если старые переменные ещё заданы, даже
    пустыми, — сервис лишь предупреждает при старте, `config.Obsolete`). Ключ даёт полный доступ к портфелю
    (позиции и верный `net_assets` приходят — проблема view-only-сессии ушла сама).
    Схема подписи — в разделе «Freedom24 / Tradernet — схема» ниже.
  - **Секреты в репозиторий не коммитить** — только `.env` / переменные окружения.
- **Погода** — либо нативная погода Times Frame (настраивается в приложении Divoom и
  читается нативными disp), либо внешний провайдер (OpenWeather/Open-Meteo) при рендере
  картинкой в варианте A.

## Правила безопасности при работе с устройством

1. **Read-before-write:** перед любой записью — `watchface_get_local`. Если `ItemList`
   пуст — НЕ писать, сперва переключиться на редактируемый циферблат
   (`watchface_set_clock_select`). Сервер сам блокирует patch при пустом ItemList.
2. **Не создавать** новый циферблат (`watchface_create_local_clock`) без явного запроса
   пользователя.
3. `watchface_reset_local_then_cloud` — **деструктивно**, использовать только по явной
   просьбе.
4. `watchface_set_clock_select` и `watchface_onoff_screen` дают видимый эффект на экране —
   подтверждать намерение.
5. В `patch.*` **не передавать `item_id`** (затрёт device-side id и сломает привязки меню),
   кроме явного переименования слота.
6. Картинки: фон — JPEG (`FF D8`) или WebP, ≤ 500 KiB, 800×1280. Элементы в бандле
   (`clock_bg.tar.gz`) — JPEG/WebP/PNG. Видимым элементам ставить `transp: 100` (иначе
   невидимы). `hier` только `0/1/2`. `alig`: `3`=центр, `4`=лево, `5`=право.

## Структура репозитория

```
/data/web/clock
├── .mcp.json                 # регистрация MCP-сервера divoom-lan (project scope)
├── .env.example              # имена ENV-переменных (секреты — в .env, он в .gitignore)
├── .gitignore                # .env, bin/, preview*.jpg, coverage
├── go.mod                    # module github.com/semelyanov86/clock
├── Taskfile.yml              # команды go-task: task ssh, build, run, preview, push, audit, deploy…
├── skills-lock.json          # лок-файл источников Go-скиллов
├── .claude/skills/           # 12 Go-скиллов (симлинки на .agents/skills/)
├── .agents/skills/           # исходники Go-скиллов
├── CLAUDE.md                 # этот файл
├── README.md                 # обзор проекта
├── cmd/clock/main.go         # точка входа: флаги/env → wiring → app.Run; режимы --once/--fake/--push
├── internal/
│   ├── config/               # Config из ENV (12-factor) + валидация
│   ├── model/                # домен (Weather, Portfolio, Instrument, NewsItem, Quote, Snapshot) + sample
│   ├── divoom/               # LAN-клиент устройства: JSON (/divoom_api) + multipart (create/replace)
│   ├── weather/              # Open-Meteo (без ключа)
│   ├── wikiquote/            # русский Викицитатник (цитаты, основной источник, без ключа)
│   ├── favqs/                # favqs.com (цитаты, англ., запасной источник)
│   ├── firefly/              # Firefly III (личные финансы): summary/basic + accounts, только GET
│   ├── immich/               # Immich: случайный снимок/видео, loopback-прокси видео для ffmpeg
│   ├── clip/                 # ffmpeg: 5 секунд видео → animated WebP ≤ 490 КиБ
│   ├── freedom/              # Tradernet API v3, запросы подписаны ключом API: getUserPositions, getStockQuotesJson, getHloc, getMarketReviews
│   ├── claudeusage/          # лимиты Claude (/usage): OAuth-токен → unified rate-limit заголовки
│   ├── codexusage/           # лимиты Codex: codex app-server → account/rateLimits/read
│   ├── antigravityusage/     # лимиты Gemini: agy --prompt /usage --output-format json
│   ├── render/               # рендер 800×1280 → JPEG; fonts/*.ttf встроены через go:embed
│   └── app/                  # снапшот-стор + планировщик фетчеров + кадровый цикл + пуш
├── reference/                # снимки реального состояния устройства
│   ├── device-clock-218-hud-finance.json   # текущая тема (референс вёрстки)
│   └── device-fonts.json                    # 161 шрифт на устройстве
└── tools/
    └── mcp-divoom-lan/       # склонированный + собранный MCP-сервер
```

## Полезные команды

```bash
# Все команды проекта (go-task)
task                      # список команд
task ssh                  # интерактивный вход на сервер Contabo (sergeyem.ru)
task audit                # полный гейт: fmt + vet + lint + race-тесты + vuln

# Пересобрать MCP-сервер
cd tools/mcp-divoom-lan && npm run build

# Быстрая проверка связи (read-only)
curl -s -X POST http://192.168.178.45:9000/divoom_api \
  -H 'Content-Type: application/json; charset=UTF-8' \
  -d '{"Command":"Sys/GetBrightness","ReturnCode":0}'

# Прочитать текущий циферблат
curl -s -X POST http://192.168.178.45:9000/divoom_api \
  -H 'Content-Type: application/json; charset=UTF-8' \
  -d '{"Command":"Device/GetLocalClockInfo","ReturnCode":0,"UseCurrentDisplayClock":1}'
```

## Go-сервис `clock` — реализован (2026-06-07)

Каркас написан и собирается; рендер проверен (превью 800×1280, < 500 KiB). E2E с реальным
устройством и секретами — отдельный шаг (см. ниже).

**Зафиксированные решения (согласованы с пользователем):**
- **Раскладка — гибрид:** закреплённая шапка (область нативных часов + дата RU + погода
  сейчас + прогноз 3ч/3дня), снизу ротация страниц по кадрам: «Портфель», «Рынки»
  (ETF×4 + индексы S&P 500/DAX и Brent с месячными графиками + курсы к ₽), «Мои финансы» (Firefly III, opt-in), «Календарь + новости +
  цитата», «Лимиты AI» (opt-in), «Фото» (Immich, opt-in). Порядок — `render.bodyPages`. (Индексы и графики добавлены 2026-12-21 по просьбе пользователя — заполнить пустой низ
  страницы «Рынки» динамикой рынков США/Европы и нормальной ценой нефти.)
- **Часы — нативный слой устройства** (`disp 4`, создаётся один раз через
  `/create_local_clock`, дальше тикает сам). Геометрия — `render.NativeClockSlot()`.
  ⚠️ **СМЕНА ФОНА (выверено вживую 2026-06-07):** `/replace_clock_dial_bg` на Times Frame
  меняет лишь КЭШ и НЕ перерисовывает живой экран — отображается фон, «вшитый» в циферблат.
  Рабочая схема смены страницы: **`PatchLocalClockInfo` (multipart `/patch_local_clock`,
  меняет реальный backdrop, ItemList сохраняется) + `SetClockSelect` (форс перерисовки).**
  Это `divoom.PatchDialBg` + `SetClockSelect` в `app.pushFrame`. Каждый кадр = одна запись
  фона во флеш — поэтому интервал держим помягче (на сервере `FRAME_INTERVAL=30s`).
  ⚠️ **ДВОЙНОЙ БУФЕР — обязателен (диагностировано 2026-08-28).** Прибор перерисовывает фон
  только когда `SetClockSelectId` называет **другой** циферблат, чем тот, что на экране;
  select уже выбранного id — тихий no-op (`ReturnCode 0`, но экран не меняется). Раньше он
  форс перерисовки давал, значит поведение сменилось на стороне устройства (код сервиса не
  менялся с 2026-08-16). Симптом: `SysUpdateTime` растёт каждые 30 с (фон пишется), нативные
  часы тикают, а страница висит — после ребута на той, что лежала во флеше. Лечение в
  `app.pushFrame`: два одинаковых циферблата (`DIVOOM_CLOCK_ID` + `DIVOOM_CLOCK_ID_B`,
  поле `App.dials`), кадр пишется в тот, что сейчас НЕ на экране, и он же выбирается —
  каждый select реальный, чужая тема не мелькает, команд столько же. Отсутствующий id
  создаётся при первом кадре в свой слот (`createDial`) и логируется для закрепления в ENV.
  Слот переключается только после подтверждённых patch+select: сбой записи повторяет тот же
  неактивный циферблат, а после неясного select (и при старте) сервис читает активный id
  (`divoom.CurrentClockID` = `Device/GetLocalClockInfo` + `UseCurrentDisplayClock`, read-only).
  Сбой чтения активного id оставляет ресинхронизацию включённой: следующий кадр спрашивает
  снова, а пока кадры чередуются (хотя бы каждый второй select — реальный).
  Одноразовый `--push` (`app.PushOnce`) идёт тем же путём: пишет неактивный циферблат пары и
  выбирает его; при одном закреплённом id, уже стоящем на экране, **или если активный id не
  прочитался** выходит с кодом 1 (`ErrRedrawUnconfirmed`). Только `DIVOOM_CLOCK_ID_B` без
  `DIVOOM_CLOCK_ID` — ошибка конфигурации. Сбой рендера не считается сбоем устройства и не
  вызывает off→on; «on» после «off» шлётся всегда (вне отмены контекста, с коротким
  тайм-аутом) и повторяется на тиках/при остановке, пока не подтвердится. Флаг «экран может
  быть выключен» пишется в `CLOCK_STATE_DIR`/`STATE_DIRECTORY` (`screen-off-pending`) до
  `off` и удаляется после подтверждённого `on`, так что его подхватывает и следующий запуск.
  ⚠️ **Условие:** в приложении Divoom выставить таймзону **Europe/Berlin** и **24ч** —
  нативный слой берёт время и формат из настроек прибора.
- **Погода — Open-Meteo, без ключа** (Гамбург, lat 53.55 / lon 9.99).
- **Цитаты — русский Викицитатник (с 2026-12-24, `internal/wikiquote`), без ключа.** Один запрос
  (`action=query&prop=revisions`) забирает wikitext страницы «Шаблон:Избранная цитата» — пул
  отобранных сообществом цитат для заглавной (152 шт., ~140 помещаются в карточку: `rows` ≤ 4).
  Порядок перемешан, но не меняется между опросами (`Client.seed`), поэтому круг проходит без
  повторов. ⚠️ Wikimedia на пачку параллельных запросов отвечает 429 с `Retry-After` — не долбить.
  **Запас — favqs.com (англ.)** (`FAVQS_API_TOKEN`, без токена — `/qotd`): спрашивается, только
  пока карточка пуста (`Deps.QuoteBackup`).
  ⚠️ favqs за концом списка (страниц было 21) отдаёт HTTP 200 с псевдоцитатой `id:0, "No quotes
  found"` — отсюда была надпись на экране; `id 0` отбрасывается, вместо пустой страницы берётся 1-я.
  Проверены и мертвы: `api.forismatic.com` (таймаут и из дома, и с сервера), `api.fisenko.net`.
- **Анимация новостей** — сменой кадра при каждом пуше (новость/цитата ротируются по
  `cycleIndex(frame, …)`), без animated WebP.
- **Динамика везде:** ▲ зелёный рост / ▼ красный падёж.

**Freedom24 / Tradernet — схема, ВЫВЕРЕННАЯ вживую (E2E 2026-06-07, переход на ключ API 2026-12-21):**
- **Транспорт — Tradernet API v3, подпись ключом** (доки `freedom24.com/tradernet-api/auth-api`,
  официальный `tradernet-sdk` 2.2.0 `Core.authorized_request`): `POST {FREEDOM_API_URL}/{cmd}`
  (дефолт `https://tradernet.com/api`), тело = параметры команды в JSON (`{}` если их нет),
  `Content-Type: application/json`, заголовки `X-NtApi-PublicKey`, `X-NtApi-Timestamp` (Unix-сек),
  `X-NtApi-Sig` = `hex(HMAC-SHA256(private, body + timestamp))`. Приватный ключ в сеть/логи не уходит.
  Проверено вживую 2026-12-21: неверная подпись → **HTTP 403** `Invalid signature provided`,
  timestamp −120 с → **HTTP 406** `Request is outdated` (подписывать каждый запрос заново; ретраи
  тоже), повтор того же timestamp **принимается** (нонса нет → параллельные фетчеры не
  синхронизируем). Ошибки шлюза: `{"error":"…","code":null}` + HTTP-статус; `freedom.HTTPError`
  несёт текст причины, если это простые слова (`safeMessage`). Ретраев нет — следующий тик фетчера.
  HTTP 200 с `error`/`errMsg` (в корне или в `result`) или `success:false` — тоже ошибка
  (`Client.bodyError`), данные рядом с ней не публикуются. Ключи, если шлюз их процитирует,
  вырезаются из текста любой ошибки клиента (`Client.scrub`, `errors.Is/As` работают).
  Команда присоединяется к пути шлюза через `url.JoinPath` (query в `FREEDOM_API_URL` сохраняется).
  ⚠️ `getNews` из SDK отвечает **404 `Command not found`** — устарел, не использовать.
- **Gateway за Cloudflare:** раньше дефолтный Go `User-Agent` → HTTP 403 (на v3 локально уже
  проходит, но браузерный UA оставлен — проверен в проде).
  ⚠️ **Только IPv4 (2026-10-25).** С 2026-10-02 Cloudflare отбивает 403 **IPv6-адрес Contabo**
  (`2a02:c207:…`), а IPv4 `79.143.176.198` пропускает (проверено `curl -4`/`-6` с сервера). Go
  предпочитает IPv6, поэтому почти все запросы (портфель, новости, котировки) три недели падали,
  изредка проскакивая по IPv4. Клиент дозванивается через `tcp4` (`freedom.ipv4Transport`).
  Котировки, не пришедшие в частичной пачке, держат последнее значение (`App.lastQuotes`) — раньше
  строка пропадала (так исчез юань 24.10).
- **Портфель — `getUserPositions`** (тело `{}`: аккаунт определяет ключ, `requestedUserId` не нужен).
  В публичных доках команды нет, но по ключу она отвечает (2026-12-21) и ответ тот же, что в старой
  сессии. Документированный `getPositionJson` отдаёт лишь `result.ps.{acc,pos}` — БЕЗ `net_assets`
  и `money_detailed`, а при недоступности сервера счетов — пустые массивы вместо ошибки; поэтому
  НЕ используем. Корень: `pos[]`, `acc[]` (кэш), `money_detailed`, `net_assets`, `totals`.
  Позиция: `i` тикер, `q` кол-во, `market_value` (в валюте позиции), `mkt_price`, `close_price`
  пред. закрытие, `bal_price_a` средняя цена покупки, **`profit_close` ОБЩИЙ P&L**,
  **`open_bal`** (=0 → бесплатная бонусная акция, отфильтровываем), `curr`/`base_currency`, `currval`.
  ⚠️ **ТОТАЛ — из `net_assets.net_assets`** (=`totals.total_trade_positions`, авторитетная сумма,
  ровно как в приложении Freedom24), а НЕ ручной суммой позиций. Валюта тотала — `net_assets.currency`
  (обычно USD); конвертим в EUR по курсам из **`money_detailed[<cur>].rate`** (валюта→RUB, у каждой
  валюты свой; `currval` в позициях НЕнадёжен — расходится по строкам даже в одной валюте, поэтому не
  использовать его для тотала). Фолбэк тотала (если нет net_assets/totals) — ручная сумма позиций+кэш.
  ⚠️ **«Динамика» позиции = ОБЩИЙ P&L** (`profit_close`/`open_bal`), НЕ дневное изменение: держим
  низколиквидные ETF (4GLD/IQQ0), которые маркируются по вчерашнему закрытию → `mkt_price==close_price`
  → дневная дельта = ложный 0. Тотал-дельта = сумма `profit_close` в EUR. (Согласовано, E2E 2026-07-01.)
- **Котировки — `getStockQuotesJson`** (документирован, `{"tickers":[…]}`) — **один запрос на все
  тикеры** (до 2026-12-21 было 8 последовательных `getSecurityInfo` с бюджетом времени на тикер).
  Ответ `result.q[]` — тот же объект котировки, что у `getSecurityInfo` (сверено по полям).
  Сопоставление по `c` без учёта регистра; неизвестные тикеры шлюз **молча выбрасывает** → лог
  `partial quote batch` + последнее значение; пустой `q[]` (бывает после рестарта сервера котировок)
  = ошибка, а не пустые карточки. Цена = `ltp`, валюта = `x_curr`/`base_currency`.
  ⚠️ **Дельта — из `pcp` (перевыверено вживую 2026-08-16, правило 07.06 было ошибочным).**
  `ClosePrice` врёт двумя способами: у валютных пар он **из 2023 года** (у `EUR/RUR` лежало 80.1
  при живых 97.70 → на экране был фейковый ▲+22 %), а у биржевых бумаг после закрытия сессии
  он **перезаписывается последней сделкой** → дневное движение схлопывается в 0.00 % (у `BRNT.EU`
  реальные −1.13 % показывались как 0). `chg` (абсолют) у валютных пар считается от того же
  протухшего close (+17.60 у `EUR/RUR`), поэтому берётся только когда сходится с `pcp`.
  Порядок в `freedom.quoteDelta`: `pcp` → `ltp−ClosePrice` → `chg`.
  Символы: рубль = **RUR** (`EUR/RUR` и т.п.); поиск тикеров — команда `tickerFinder`.
- **Индексы (выверено вживую 2026-12-21):** `SP500.IDX`, `NASDAQ.IDX`, `DAX.IDX`, `FTSE.IDX`
  (и `DJI30.IDX` — у него в котировке мусорные bid/ask) отвечают в `getStockQuotesJson`;
  Euro Stoxx 50 / CAC / MDAX под `.IDX` **нет**. У индексов `ClosePrice` тоже врёт (у S&P 7196.6
  при закрытии пятницы 7301.33), `pcp`/`chg` верные → правило `pcp` выше работает и для них.
  Индекс показывается в пунктах (`Currency=""`), подписи — `app.indexLabel`.
- **Нефть = ближний фьючерс Brent MOEX (`FREEDOM_BRENT_SYMBOL=BR`, РЕШЕНО 2026-12-21).** Цены
  самой Brent ($/барр.) в Tradernet нет (ни `.IDX`, ни ICE-фьючерсов), а `BRNT.EU` — ETC в евро
  (€88.55 при Brent ~$90), это не «цена нефти». Зато есть фьючерсы MOEX `BR<месяц><год>`
  (`BRF7` = BR-1.27, объём ~300 тыс. контрактов/день): цена в **$ за баррель**, расчёт по ICE
  Brent, шлюз пишет валюту RUR (валюта расчётов) → сервис ставит `$`. `app.frontBrent`: в месяце
  m берётся контракт m+1, за 4 дня до конца месяца — m+2 (последний день торгов BR — экспирация
  ICE в конце месяца перед месяцем поставки; истёкшие контракты `getHloc` уже не отдаёт).
  Любое другое значение `FREEDOM_BRENT_SYMBOL` — фиксированный тикер (как раньше `BRNT.EU`).
  Внешние источники проверены и отброшены: Yahoo (`BZ=F`) → HTTP 429, Stooq → JS-челлендж.
- **Графики — `getHloc`** (doc `quotes-get-hloc`; параметры как у SDK `get_candles`: `id`,
  `count:-1`, `timeframe:1440` (мин), `date_from`/`date_to` `"02.01.2006 15:04"` по Москве,
  `intervalMode:"OpenRay"`). Ответ: `hloc[sym]` = `[[high, low, open, close], …]`,
  `xSeries[sym]` = Unix-время начала бара (полночь МСК). У S&P есть пустые бары на субботу
  (`h=l=o=c`, объём 0), у BR — настоящие выходные сессии, у DAX — только закрытия с объёмом 0;
  `app.chartSeries` выкидывает выходные и подменяет/дописывает последнюю точку живой ценой.
  Шлюз может добавить бар ДО `date_from` → `app.barsSince` обрезает, чтобы «за месяц» у всех
  карточек считалось от одной даты. Опрос — `HISTORY_INTERVAL` (30m), история старше 24 ч не
  рисуется; без свежей котировки карточка — «нет данных» без графика.
- `getMarketReviews` (новости) → `list[]` с `title`/`date`. Дата — `"2026.12.24 17:30:00"` по
  **Москве** (`freedom.gatewayZone`); до 2026-12-24 формат не разбирался, дата была пустой.

**Запуск:**
- `clock --ambient on|off` — переключить боковую подсветку прямо сейчас и выйти (`on` = случайный вид).
- `task preview` — 6 страниц на фейковых данных → `preview_*.jpg` (без сети/устройства).
- `task preview:live` / `task push` — реальные данные (читает `.env`), пуш на устройство.
- `task run` — сервисный цикл; `task build` / `build:linux` / `deploy`.
- Превью без секретов: `./bin/clock --once --fake --frame {0|1|2|3|4|5} --out f.jpg`.

**Вёрстка (render) — два правила (2026-12-21):** `r.text` центрирует по высоте строки gg, и
заглавные/цифры оказываются на ~0.2·size ниже `y`; чтобы текст стоял по центру фигуры (чип,
полоса, точка), — `r.textMid` (центр заглавных, по метрикам шрифта; им же рисуется текст в
чипах). Акцентная полоса `fillPanelEdge` обрезается по скруглённому контуру панели (`Clip` +
обязательный `ResetClip`: `gg.Pop` маску НЕ восстанавливает) — раньше скруглённый прямоугольник
шириной 7 и радиусом 18 торчал за углы «скобкой». Графики — `render.drawPriceChart`.

**Страница календаря (`render/info.go`, `calendar.go`, переделана 2026-12-24):** высоты панелей
постоянные — 4–6 недель делят высоту панели календаря, цитата получает остаток. Номера недель ISO,
полоса текущей недели, дни соседних месяцев приглушены. Кегль новости и цитаты подбирает
`r.fitText` (самый крупный, в который текст влезает целиком; многоточие — крайняя мера).

**Шрифты встроены через `go:embed`** (`internal/render/fonts/DejaVu*`) → бинарь самодостаточный,
системные шрифты на сервере не нужны.

**Безопасность (после security-review, 2026-06-07):**
- **Строгая валидация ENV:** значение, заданное, но некорректное, — ошибка старта (не тихий
  дефолт); проверяются порт, интервалы, lat/lon, таймзоны, схема `FREEDOM_API_URL`.
- **`.env` → `chmod 600`** (см. `.env.example`); на сервере — systemd `EnvironmentFile` 0600.
- **Логи Freedom не текут:** тело ответа логируется только при `FREEDOM_LOG_BODIES=true`
  (для E2E), и даже тогда чувствительные ключи в любом написании (`accountId`/`account_id`,
  `accessToken`, `session_id`, …, плюс подстроки token/secret/session/login/account) заменяются
  на `[redacted]`, строки вне белого списка (тикер, валюта, дата, заголовок) — на `[text]`,
  тело режется до 500 байт; ключи API не логируются никогда, не-JSON — только размер.
  Тексты ошибок брокера (`freedom.APIError`) попадают в ошибку лишь если это простые слова
  (`safeMessage`), иначе `[message withheld]`.
- **Внешние URL** (`FREEDOM_API_URL`, `CLAUDE_API_URL`, `CLAUDE_OAUTH_TOKEN_URL`) — только
  https (http — лишь loopback для тестов), без userinfo; ошибки валидации называют
  переменную, но не URL; транспортные ошибки проходят `hardening.StripURL`. HTTP-клиенты не
  следуют редиректам.
- **Дочерние CLI** (`codex`, `agy`) получают минимальное окружение (`hardening.ChildEnv`),
  их stderr и тексты ошибок проходят `hardening.Summarize` (маскировка токенов, усечение).
  Они запускаются в своей группе процессов (`hardening.IsolateProcessGroup`): отмена убивает
  всю группу, а помощники, пережившие CLI, добиваются до возврата `Fetch`.
- **MCP-инструмент укреплён** (`tools/mcp-divoom-lan`, аудит 2026-12-21): цель — только пары
  `host:port` из `DIVOOM_ALLOWED_HOSTS` (голый host = порт `DIVOOM_DEVICE_PORT`; пусто =
  `DIVOOM_DEVICE_HOST:PORT`; ничего не задано — все вызовы запрещены), редиректы — ошибка;
  файловые инструменты работают только при `DIVOOM_ASSET_ROOT` (отдельный каталог
  `assets/divoom`, не корень проекта — там `.env`), читают лишь обычные файлы внутри него с
  лимитом `DIVOOM_MAX_UPLOAD_BYTES`; ответы устройства ≤ `DIVOOM_MAX_RESPONSE_BYTES` (4 MiB),
  с полем `ok`. `watchface_patch_local` пишет только после предварительного чтения с JSON-объектом,
  числовым `ReturnCode 0` и непустым `ItemList`; `watchface_raw_command` с
  `Channel/SetAmbientLight` требует все пять полей. Проверка: `node scripts/security-selftest.mjs`
  (35 сценариев). Шаблон — `.mcp.json.example`.
- **HTTP-клиенты:** таймаут + `io.LimitReader` (4 MiB) на каждом ответе; ошибки оборачиваются `%w`.

### Страница «Мои финансы» — Firefly III (opt-in, 2026-12-22)

Третья страница, сразу после «Рынков» (место выбрал пользователь): карточки «Баланс» и «Расходы»,
ниже панель счетов. Код: `internal/firefly`, `render/finances.go`. Выверено вживую на Firefly III 6.7.20.

- **ENV:** `FIREFLY_SERVER` (именно так, не `FIREFLY_URL`) + `FIREFLY_TOKEN` — только парой;
  `FIREFLY_EXCLUDE_ACCOUNTS` (деф. «Инвестиционный счёт,Paypal» — исключил пользователь; пусто =
  показать все), `FIREFLY_INTERVAL` (деф. 10m). Без пары страницы нет в ротации.
- **Период — с 1-го по сегодня в `CLOCK_TZ`.** Расходы сравниваются с теми же днями прошлого месяца
  (31-го — последний день более короткого месяца), счета — с началом текущего месяца: ровно колонка
  «Разность баланса» в веб-интерфейсе (сверено со скриншотом пользователя 2026-12-22).
- `summary/basic?start&end` → ключи `balance-in-<CUR>`, `earned-in-<CUR>`, `spent-in-<CUR>`
  (расход отрицательный), `monetary_value` строкой. Валюта — `primary_currency_code` счетов. В пустом
  периоде приходят нули; нет ни одного `balance-in-*` — ошибка, а не ноль.
- `accounts?type=asset&start&end` → `current_balance` и `balance_difference` одним запросом.
  ⚠️ `balance_difference` считается **от конца дня ПЕРЕД `start`** (проверено на 5 датах): `start` =
  1-е даёт изменение с начала месяца вместе с операциями 1-го числа. Без `start`/`end` поле `null`.
  ⚠️ `accounts` требует `start` **строго раньше** `end`, иначе HTTP 422 (`summary/basic` равные даты
  принимает). 1-го числа они совпадали, и страница весь день не обновлялась (2027-01-01), поэтому
  у `accounts` `end` — всегда конец месяца (решение пользователя); `current_balance` от `end` не
  зависит. У `summary/basic` `end` остаётся сегодняшним: расходы сравниваются день в день.
- **Цвета:** у расходов обратные (`render.spendColor`: рост — красный), у счетов обычные.

### Страница «Фото» — Immich (opt-in, 2027-01-01)

Последняя в ротации. Код: `internal/immich`, `internal/clip`, `render/photo.go`, `app.showClip`.
Выверено вживую на Immich 4.0.1.

- **ENV:** `IMMICH_URL` + `IMMICH_KEY` только парой (права `asset.read` + `asset.view`),
  `IMMICH_VIDEO_CHANCE` (30), `IMMICH_FRAME_INTERVAL` (деф. ⅔ `FRAME_INTERVAL` — пользователь просил
  показывать чуть меньше остальных страниц), `FFMPEG_BIN`, `DIVOOM_CLOCK_ID_VIDEO`.
- **Выбор:** `POST search/random` `{size:1,type,visibility:"timeline"}`. Видео в библиотеке < 3 %,
  поэтому тип выбирается отдельно, по `IMMICH_VIDEO_CHANCE`, а не поровну по всем файлам. Картинка —
  `thumbnail?size=preview` (уже повёрнута по EXIF). `duration` в 4.x — миллисекунды числом.
- **Следующий снимок** грузится после показа предыдущего (`store.needsPhoto`, проверка раз в минуту).
  Показ засчитывается и при сбое записи, чтобы непринятый прибором файл не возвращался вечно.
- **Фото** идёт обычным путём (пара циферблатов), бюджет JPEG — 200 КБ: 2027-01-01 с сервера прошли
  32/32 загрузки до 408 КБ (у остальных страниц бюджет прежний, 110 КБ).
- **Видео — что умеет прибор (проверено пользователем на экране 2027-01-01):** MP4 не играет, но
  animated WebP элементом `disp 13` играет, и кадр 400×640 сам растягивается на слот 800×1280.
  Предел — **500 КиБ на элемент** (`bundle element image exceeds 500KiB limit`), поэтому 5 с, 8 fps,
  ~370 тыс. пикселей, дальше лесенка качества `clip.ladder`.
  Нужен отдельный циферблат с элементом-картинкой (`App.videoDial`): он не входит в двойной буфер, и
  после него выбор любого циферблата пары — реальное переключение.
  ⚠️ `transp:0` нативные часы **не скрывает** (патч принимается, цифры видны) — пользователя это
  устроило: часы остаются и поверх вертикальных снимков. По той же причине нельзя «спрятать» слой
  видео, поэтому фото не показываются на видео-циферблате.
- **ffmpeg** читает видео через loopback-прокси со случайным путём (`immich.serveVideo`): ключ не виден
  в `ps`, скачиваются только нужные куски (файлы бывают по 200 МБ). В библиотеке есть битые ролики:
  `-xerror` → ошибка → показывается кадр-превью.

### Виджет «Лимиты AI» — Claude + Antigravity + Codex (opt-in, 2026-06-07 / 2026-07-12 / 2026-11-21)

Опциональная последняя страница ротации: **три горизонтальные панели** сверху вниз — **Claude**
(5 часов | неделя), **Antigravity · Gemini** (5 часов | неделя), **Codex** (один счётчик на всю
ширину: недельное окно основного bucket'а, а если в ответе только 5-часовое — оно, с подписью
«5 ЧАСОВ», `render.codexSlot`). Новости и лимиты AI старше 24 ч скрываются (`model.MaxDataAge`,
`app.store.snapshot`), цитата дня — исключение. Высота панелей делится поровну,
позиции внутри счётчика (`render.usageMeter`) — доли высоты слота, поэтому раскладка
подстраивается сама. Все счётчики показывают **израсходованную** долю (цвет: <60 % зелёный,
<85 % жёлтый, дальше красный). (До 2026-11-21 была сетка 2×2 с карточкой «давление/ветер»
над Codex — удалена вместе с запросом `pressure_msl` к Open-Meteo.)
Пакет `internal/claudeusage` читает OAuth-токен
Claude Code из `~/.claude/.credentials.json` и шлёт микро-`messages`-запрос (`max_tokens:1`,
системный промпт Claude Code, `anthropic-beta: oauth-2025-04-20`) на `api.anthropic.com`, забирая
заголовки `anthropic-ratelimit-unified-5h/7d-utilization` + `-reset`. **Подтверждено вживую**
(`count_tokens` заголовки НЕ отдаёт; `messages` — отдаёт).

- **Opt-in независимо:** `CLAUDE_USAGE_ENABLED`, `CODEX_USAGE_ENABLED`, `ANTIGRAVITY_USAGE_ENABLED`
  (по умолчанию все выкл). Страница появляется, если доступен хотя бы один источник
  (`render.hasUsage`); остальные показывают placeholder «НЕТ ДАННЫХ». После ошибки остаются последние успешные данные с меткой «УСТАРЕЛО».
- **«Серая зона»:** подписочный OAuth-токен вне Claude Code + недокументированные заголовки —
  могут сломаться. Каждый опрос тратит ~1 токен той же квоты, что показывает.
- **Где креды:** токен читается на каждый опрос. **Авто-рефреш — через официальный `claude` CLI (РЕШЕНО, 2026-06-10).**
  Историю: сначала пробовали refresh_token-обмен прямо в Go-сервисе, но token-эндпоинт `https://platform.claude.com/v1/oauth/token`
  **отбивает «сырой» запрос HTTP 429** (видимо, отличает настоящий Claude Code от самодельного; браузерный UA не помог), и так
  13/13 попыток даже с backoff. При этом `claude -p "ok"` обновляет токен с этого же сервера без проблем. **Поэтому пивот:**
  токен продлевает сам CLI через systemd-сервис-демон `claude-token-refresh.{sh,service}` (см. `deploy/`): **event-driven,
  без polling** — спит ровно до `expiresAt`, будит `claude -p` один раз для refresh, снова спит ~8ч; backoff (15м→30м→60м→2ч)
  при сбое. `claude` НЕ обновляет здоровый токен (рефрешит только у/после истечения), поэтому будим в момент истечения →
  разрыв виджета ~10–15 сек на цикл (пока `claude` отрабатывает) — это ок.
  Go-рефреш оставлен в коде, но **выключен по умолчанию** (`CLAUDE_OAUTH_REFRESH=false`); ре-арм/проверка вручную:
  `clock --refresh-claude-token`. Если в нём, юнит `clock.service` должен иметь `ReadWritePaths=/home/sergey/.claude`.
  **Урок:** не долбить token-эндпоинт сырыми запросами — серия 429 ничего не даёт (ночь 8→9 июня: 192 × 429 без backoff,
  токен так и не обновился). Только официальный клиент.
- **ENV:** `CLAUDE_USAGE_ENABLED`, `CLAUDE_CREDENTIALS_PATH` (деф. `~/.claude/.credentials.json`),
  `CLAUDE_USAGE_MODEL` (деф. `claude-haiku-4-5-20251001`), `CLAUDE_API_URL`, `CLAUDE_USAGE_INTERVAL` (деф. 5m),
  `CLAUDE_OAUTH_REFRESH` (деф. **false** — рефреш делает CLI-таймер, см. выше), `CLAUDE_OAUTH_TOKEN_URL`, `CLAUDE_OAUTH_CLIENT_ID`.
- **Codex:** `internal/codexusage` на каждый опрос запускает короткоживущий
  `codex app-server --stdio`, выполняет `initialize` → `initialized` →
  `account/rateLimits/read` и читает только основной backward-compatible bucket
  `result.rateLimits`. Модельный turn не создаётся; Spark bucket намеренно не показывается.
  JSONL и stderr ограничены по размеру, процесс привязан к context timeout.
- **Codex ENV:** `CODEX_USAGE_ENABLED`, `CODEX_BIN` (на production абсолютный
  `/home/sergey/.local/bin/codex`), `CODEX_USAGE_INTERVAL` (деф. 5m). В systemd заданы
  `HOME`, `CODEX_HOME` и writable `/home/sergey/.codex`, чтобы официальный CLI управлял auth/cache.
- **Codex E2E:** основной bucket подтверждён через новый Go-клиент локально 2026-07-12;
  официальный app-server отдельно проверен на `sergeyem.ru` (Codex CLI 0.144.1).
- **Antigravity (Gemini):** `internal/antigravityusage` на каждый опрос запускает
  `agy --prompt /usage --output-format json` (~2.5 с, **0 токенов**, `num_turns:0` — slash-команда
  отвечает из quota-сервиса Google без модельного turn'а). Из JSON берётся
  `command.data.groups[].buckets[]` группы Gemini (id `gemini-5h` / `gemini-weekly`, фолбэк — имя
  группы «Gemini…»): `window` `5h` → Primary, `weekly` → Secondary, `reset_time` RFC3339.
  ⚠️ CLI отдаёт **остаток** (`remaining_fraction`), сервис показывает **расход** = `1 − remaining`
  (как у Claude/Codex) — т.е. «69 % осталось» в `agy` = «31 %» на экране. Дневного лимита у
  Antigravity нет — только 5-часовой и недельный. Группа «Claude and GPT models» игнорируется.
  stdout ≤ 1 MiB, stderr ≤ 16 KiB, `WaitDelay` 2 с (agy поднимает MCP-подпроцессы).
- **Antigravity ENV:** `ANTIGRAVITY_USAGE_ENABLED`, `ANTIGRAVITY_BIN` (на production абсолютный
  `/home/sergey/.local/bin/agy`), `ANTIGRAVITY_USAGE_INTERVAL` (деф. 5m). agy пишет логи/кэш в
  `~/.gemini/antigravity-cli` (логи сам ротирует, держит 50 шт.) → в systemd нужен writable
  `/home/sergey/.gemini` (`deploy/clock.service`). Live-тест: `ANTIGRAVITY_USAGE_LIVE=1 go test
  -run TestFetchLive ./internal/antigravityusage/`. На `sergeyem.ru` agy 1.5.13 установлен и
  залогинен (проверено 2026-11-21).
- Превью: `./bin/clock --once --fake --frame 4 --out preview_ai_limits.jpg`.

## Статус

- [x] MCP-сервер установлен, собран, зарегистрирован в `.mcp.json`.
- [x] Связь с устройством проверена (read-only + end-to-end через MCP stdio).
- [x] API и возможности изучены, снимки устройства сохранены в `reference/`.
- [x] Go-скиллы подключены (`.claude/skills`, `skills-lock.json`), правила в CLAUDE.md.
- [x] Сервер Contabo изучен (`ssh sergeyem.ru`), конвенции деплоя задокументированы.
- [x] `Taskfile.yml` создан (`task ssh` + Go-loop + preview + push + deploy).
- [x] Архитектура Go-сервиса согласована и реализована (`go.mod`, `cmd/clock`, `internal/*`).
- [x] Дизайн циферблата согласован (гибрид) и отрендерен (превью проверены).
- [x] Интеграция Freedom24 — **выверена вживую (E2E 2026-06-07):** WAF-фикс (браузерный UA),
      `getUserPositions` вместо getOPQ, дельта из `ltp−ClosePrice`, символы RUR/`BRNT.EU`,
      фильтр бонусных акций (`open_bal=0`). **С 2026-12-21 — только ключ API** (Tradernet API v3,
      подпись HMAC), логин/пароль удалены; котировки одним `getStockQuotesJson`.
- [x] Интеграция погоды (Open-Meteo) + Викицитатник/favqs (цитаты) + unit-тесты (httptest, `-race`).
- [x] Рендер/пуш циферблата реализованы (multipart 1-в-1 по firmware, тесты).
- [x] **E2E данных:** все 4 страницы отрендерены на реальных данных (`live_*.jpg`), баланс
      €11 760 + позиции, рынки, погода, новости, цитата, лимиты Claude — всё корректно.
- [ ] **E2E устройства:** первый `task push` → запомнить `ClockId` в `DIVOOM_CLOCK_ID`;
      выставить на приборе Берлин+24ч. (изображения в часы пока НЕ отправлялись.)
- [x] Виджет «Лимиты AI» (opt-in): Claude + Antigravity/Gemini + основной Codex bucket, три панели
      (Claude 5ч/неделя, Gemini 5ч/неделя, Codex неделя),
      независимые partial/stale состояния и live-проверенные источники (см. подраздел выше).
- [x] Страница «Фото» (Immich): фото и видео, проверка видео на приборе (см. подраздел выше).
- [x] Боковая RGB-подсветка по расписанию (вкл 07:00 со случайным видом / выкл 22:30) — в сервисе,
      `AMBIENT_*` в ENV, проверено на устройстве и на сервере (2026-08-10).
- [x] Деплой на Contabo: WireGuard-туннель до `192.168.178.45`, site-юзер `sergey`, systemd-юнит
      `clock.service`, авто-деплой через GitHub Actions. Рефреш OAuth-токена Claude решён в коде
      (см. подраздел выше + `deploy/clock.service` с writable homes Claude/Codex).
