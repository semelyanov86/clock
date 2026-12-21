# clock — кастомный циферблат для Divoom Times Frame

Проект для разработки собственного **циферблата (watchface)** на устройство
**Divoom Times Frame**, который показывает:

- 💹 **финансовую информацию из Freedom24** (Tradernet API, read-only);
- 🕐 **часы** (время, дата, день недели);
- 🌤️ **погоду** (текущая + прогноз).

Управление устройством идёт через MCP-сервер
[`mcp-divoom-lan`](https://github.com/DivoomDevelop/mcp-divoom-lan), который оборачивает
LAN-API Divoom в инструменты для Claude Code.

> Референс желаемого вида — встроенная тема **«HUD Finance»**, которая уже стоит на
> устройстве. Её финансовые виджеты тянут данные из облака Divoom; наша цель — показывать
> **свои** данные из Freedom24.

## Оборудование

| Параметр          | Значение                                   |
|-------------------|--------------------------------------------|
| Модель            | Divoom Times Frame (`DeviceType: "Frame"`) |
| IP в локальной сети | `192.168.178.45` (закреплён в FRITZ!Box) |
| Порт LAN API      | `9000` (HTTP)                              |
| DeviceId          | `300378939`                                |
| Разрешение холста | 800 × 1280 (портрет)                       |
| Роутер (шлюз)     | AVM FRITZ!Box 7690 @ `192.168.178.1` (WireGuard) |

## Структура репозитория

```
.
├── .mcp.json                 # регистрация MCP-сервера divoom-lan (project scope)
├── CLAUDE.md                 # инструкции и техсправка для сессий Claude Code
├── README.md                 # этот файл
├── assets/divoom/            # единственный каталог, откуда MCP может загружать файлы (DIVOOM_ASSET_ROOT)
├── cmd/clock/                # точка входа Go-сервиса и разовых команд
├── internal/                 # app, render, divoom, freedom, weather, favqs, *usage, config, hardening
├── deploy/                   # серверная инфраструктура (systemd, WireGuard и т.п.)
│   ├── clock.service         # эталон юнита сервиса (Type=notify, песочница)
│   ├── claude-token-refresh.{sh,service} # продление OAuth-токена Claude официальным CLI
│   ├── wg0.conf.example      # шаблон WireGuard-конфига Contabo (без секретов)
│   ├── wg-reresolve-wg0.sh   # переразрешение endpoint при смене домашнего IP
│   ├── wg-reresolve.service  # systemd-юнит (oneshot) для скрипта выше
│   └── wg-reresolve.timer    # systemd-таймер (раз в 2 мин)
├── reference/                # снимки реального состояния устройства
│   ├── device-clock-218-hud-finance.json   # текущая тема (референс вёрстки)
│   └── device-fonts.json                    # 161 шрифт, установленный на устройстве
└── tools/
    └── mcp-divoom-lan/       # склонированный и собранный MCP-сервер (Node.js/TS)
```

## Установка и настройка

MCP-сервер уже склонирован, собран и зарегистрирован. Если нужно повторить с нуля:

```bash
# 1. Клонировать и собрать MCP-сервер
git clone https://github.com/DivoomDevelop/mcp-divoom-lan.git tools/mcp-divoom-lan
cd tools/mcp-divoom-lan && npm ci && npm run build && node scripts/security-selftest.mjs

# 2. Зарегистрировать MCP-сервер в проекте (создаёт .mcp.json)
cd /data/web/clock
claude mcp add divoom-lan --scope project \
  -e DIVOOM_DEVICE_HOST=192.168.178.45 \
  -e DIVOOM_DEVICE_PORT=9000 \
  -e DIVOOM_TIMEOUT_MS=45000 \
  -e DIVOOM_ALLOWED_HOSTS=192.168.178.45 \
  -e DIVOOM_ASSET_ROOT=/data/web/clock/assets/divoom \
  -- node /data/web/clock/tools/mcp-divoom-lan/dist/index.js
```

> ⚠️ В `tools/mcp-divoom-lan` закреплена **локальная** ревизия с доработками безопасности
> (allowlist `host:port`, запрет редиректов, лимиты ответа, файлы только из
> `DIVOOM_ASSET_ROOT`). В upstream её нет, поэтому чистый `git clone` из шага 1 получит
> версию **без** этих ограничений — до публикации ревизии в доступный форк переносите
> каталог из рабочей копии. Шаблон настроек — `.mcp.json.example`.

Инструменты MCP появляются в **новой** сессии Claude Code (сервер стартует при запуске
сессии).

## Проверка связи

Read-only команды, безопасны:

```bash
# Яркость + тип устройства
curl -s -X POST http://192.168.178.45:9000/divoom_api \
  -H 'Content-Type: application/json; charset=UTF-8' \
  -d '{"Command":"Sys/GetBrightness","ReturnCode":0}'

# Текущий циферблат целиком
curl -s -X POST http://192.168.178.45:9000/divoom_api \
  -H 'Content-Type: application/json; charset=UTF-8' \
  -d '{"Command":"Device/GetLocalClockInfo","ReturnCode":0,"UseCurrentDisplayClock":1}'
```

✅ Связь проверена: устройство отвечает (`ReturnCode: 0`, `DeviceType: "Frame"`),
MCP-сервер протестирован end-to-end по stdio (18 инструментов, 9 ресурсов, живой вызов
вернул HTTP 200).

## Возможности устройства (через MCP)

**Чтение:** инфо о циферблате, список шрифтов, яркость, маркет.
**Управление:** переключение циферблата, яркость, вкл/выкл экрана.
**Запись:** патч полей циферблата, замена фона, создание локального циферблата, загрузка
файлов, сброс.
**Каталоги-помощники:** `disp` (194 типа элементов), шрифты, готовые шаблоны, подсказки по
вёрстке.

Подробности по протоколу, инструментам и `disp` id — в [`CLAUDE.md`](./CLAUDE.md).

Циферблат собирается из элементов `ItemList`, у каждого свой тип `disp` (что рисуем:
часы, дата, погода, картинка), геометрия (`x/y/w/h`, холст 800×1280), шрифт и цвета.
Время/дата/погода умеют обновляться **нативно на устройстве**. А свои данные (Freedom24,
RSS, курсы, цитата) **рендерим в картинку и пушим** на устройство — pull (часы сами тянут
наш URL) на Times Frame **не работает**, проверено 3 способами (см. [`CLAUDE.md`](./CLAUDE.md)).

## Источники данных

### Freedom24 (Tradernet API) — полная сессия, только команды чтения

Циферблат **только читает** финансовые данные и **никогда не совершает сделок**: код шлёт
лишь `authByLogin`, `getUserPositions`, `getSecurityInfo` и `getMarketReviews`.

Режим сессии задаёт `FREEDOM_VIEW_ONLY`, **по умолчанию `false` — полная сессия**
(`viewOnlyMode: false`). Причина (E2E 2026-06-07): в `viewOnlyMode: true` Tradernet скрывает
позиции (`pos[]` пуст) и отдаёт неполный тотал, и страница «Портфель» теряет смысл.
Безопасность обеспечивается тем, что сервис не отправляет торговых команд; при старте он
пишет в журнал, в каком режиме работает. `FREEDOM_VIEW_ONLY=true` включает ограниченную
сессию ценой детализации портфеля.

```json
{
  "cmd": "authByLogin",
  "params": {
    "login": "user@example.com",
    "password": "***",
    "viewOnlyMode": false,
    "rememberMe": 1,
    "getAccounts": false,
    "userId": 1234
  }
}
```

- Отсутствующие или некорректные данные никогда не показываются как ноль: недоступный блок —
  «нет данных», сумма без курса для EUR показывается в исходной валюте, неудачное обновление
  помечается «УСТАРЕЛО», данные старше 24 ч (погода, портфель, рынки, новости, лимиты AI)
  скрываются; цитата дня — исключение. Курс без курсовой таблицы `money_detailed` не
  берётся из построчных `currval`: итог тогда остаётся в валюте брокера. Неизвестное дневное
  изменение показывается «—», а не «0.00%».
- Неудачный вход запоминается на минуту: ожидающие запросы и остаток пачки котировок получают
  ту же ошибку, а не отправляют `authByLogin` с теми же данными ещё раз. Текст ошибок брокера
  попадает в журнал только если это простые слова (без цифр, `@`, `=`, `:`).
- Истёкшая сессия (HTTP 401 или «not logged») приводит к одному повторному входу, общему для
  параллельных запросов; повторный отказ — ошибка, а не пустой портфель.

- При `getAccounts: true` приходит список аккаунтов → выбираем `userId` → повторный вызов
  с этим `userId` и `getAccounts: false`. `rememberMe: 1` держит сессию ~2 недели.
- Альтернатива — авторизация по public/private ключам (раздел «Ключ API» в Tradernet).
- Доки: <https://freedom24.com/tradernet-api>. Есть Python SDK и community PHP SDK.
- **Секреты не коммитим** — только `.env` / переменные окружения.

### Погода

Нативная погода Times Frame (настраивается в приложении Divoom) либо внешний провайдер
(OpenWeather / Open-Meteo) при рендере фона картинкой.

## Архитектура (РЕШЕНО)

Устройство доступно только в домашней сети, Contabo — снаружи, домашний ПК не всегда
включён. Решение — задействовать всегда-включённый роутер **FRITZ!Box 7690** с встроенным
**WireGuard**:

```
Contabo (всегда онлайн): Go-сервис
   ├─ Freedom24 (read-only) + погода + RSS Habr + курсы + цитата
   ├─ рендерит картинку 800×1280
   └─ пушит на часы ──┐
                      │  WireGuard-туннель Contabo ↔ FRITZ!Box 7690
   FRITZ!Box 7690 ◄───┘  (роутер всегда включён)
        │ домашняя сеть
   Divoom Times Frame (192.168.178.45:9000)
```

- **Pull не работает** на Times Frame (часы не тянут наш URL — проверено 3 способами,
  см. [`CLAUDE.md`](./CLAUDE.md)) → используем **push рендереной картинки**.
- **WireGuard** даёт Contabo доступ в домашнюю LAN; ничего не торчит в открытый интернет.
- Нового железа не нужно, ПК может быть выключен, обновления 24/7.
- **Живые часы** — нативным `disp`-слоем поверх картинки (устройство само обновляет время
  между пушами данных).
- Смена страницы — двойной буфер: два одинаковых циферблата (`DIVOOM_CLOCK_ID`,
  `DIVOOM_CLOCK_ID_B`); кадр пишется `PatchLocalClockInfo` в тот, что сейчас не на экране,
  затем выбирается он. Повторный выбор активного циферблата прибор игнорирует, поэтому после
  сбоя записи повторяется тот же неактивный циферблат, а после неясного выбора сервис
  спрашивает у прибора, какой циферблат показан.
- План Б: дешёвый always-on узел дома (Raspberry Pi) как пушер — с FRITZ!Box не нужен.

## Запуск Go-сервиса

```bash
task preview                 # 4 страницы на синтетических данных → preview_*.jpg (без сети)
task preview:live FRAME=1    # реальные данные (.env, права 600) → preview.jpg (права 600)
task push                    # показать кадр на устройстве (пишет неактивный циферблат пары)
task run                     # сервисный цикл
task audit                   # проверки CI без записи: gofmt -l, vet, tidy, race, lint, govulncheck, статическая сборка, тест deploy-скрипта
```

Флаги `clock`: режимы `--once`, `--ambient on|off`, `--refresh-claude-token`
взаимоисключающие; `--fake`, `--frame`, `--out`, `--push` допустимы только с `--once`.
С `--push` файл пишется, только если указан `--out`. Коды выхода: `0` — успех, `1` — ошибка
(в т.ч. подсветка, прочитанная обратно, не совпала с запрошенной, или перерисовка не
подтверждена: кадр записан в уже показанный циферблат при отсутствии `DIVOOM_CLOCK_ID_B` либо
не удалось прочитать, какой циферблат на экране), `2` — неверные
аргументы. `.env` подгружают только `run`, `preview:live` и `push`, и лишь при правах `600`;
тесты и линтер его не видят.

Сервис сообщает systemd о готовности (`Type=notify`, `READY=1` после первого кадра,
`STATUS=ok` или причина, по которой кадр не дошёл до устройства; если первый кадр не
закончился за 90 с — `degraded: first frame still pending`). Запись в сокет уведомлений
ограничена секундой. Деплой (`deploy.yml`) запускает тот же CI, что и pull request,
загружает бинарь и `deploy/remote-swap.sh` и запускает скрипт на сервере в отвязке от SSH
(`setsid nohup`). Скрипт ставит релиз, проверяет, что сервис активен, не перезапускался и не
сменил PID за 20 с, и только тогда записывает его как `clock.good`. Иначе он возвращает
`clock.good`, сбрасывает `start-limit` (`systemctl reset-failed`), перезапускает сервис и
проверяет его ещё раз. Workflow опрашивает `.deploy-status`
(`ok` / `rolled-back` / `rollback-failed`) и журнал сервиса не выводит. Сценарии скрипта
проверяет `deploy/test-remote-swap.sh` (подставные `sudo`/`systemctl`, в CI и `task audit`).

Флаг незавершённого восстановления экрана (`off` отправлен, `on` не подтверждён) хранится в
`CLOCK_STATE_DIR` / `STATE_DIRECTORY` (юнит: `StateDirectory=clock`), поэтому следующий
запуск сначала включает экран.

## Деплой и WireGuard

Go-сервис крутится на Contabo (`ssh sergeyem.ru`) под systemd и пушит картинку на
устройство `192.168.178.45:9000` через **WireGuard-туннель** до домашнего FRITZ!Box.
Файлы инфраструктуры лежат в [`deploy/`](./deploy/).

### 1. Туннель WireGuard (Contabo ↔ FRITZ!Box 7690)

FRITZ!Box — **сервер** WireGuard, Contabo — **клиент**.

1. На FRITZ!Box: *Internet → Freigaben → VPN (WireGuard) → «Einzelgerät verbinden»*
   (нужно подтвердить нажатием физической кнопки на роутере). Экспортировать
   сгенерированный конфиг пира.
2. На Contabo создать `/etc/wireguard/wg0.conf` по шаблону
   [`deploy/wg0.conf.example`](./deploy/wg0.conf.example), перенеся туда ключи из экспорта.
   **Две обязательные правки** сгенерированного FRITZ!Box-конфига:
   - `AllowedIPs = 192.168.178.0/24` — **только** домашняя сеть (в экспорте стоит
     `0.0.0.0/0`, который увёл бы весь трафик сервера в туннель);
   - **удалить строки `DNS = …`** (иначе перехватят резолвер сервера).
3. Поднять и включить туннель:

   ```bash
   sudo install -m 0600 -o root -g root wg0.conf /etc/wireguard/wg0.conf
   sudo systemctl enable --now wg-quick@wg0
   sudo wg show wg0          # проверка: должен появиться peer и свежий handshake
   ping -c3 192.168.178.45   # устройство доступно через туннель
   ```

### 2. Авто-переразрешение endpoint при смене домашнего IP

`Endpoint` в конфиге — это **MyFRITZ!-DDNS-имя** (`…myfritz.net`), потому что домашний
IPv6-префикс провайдер ротирует примерно **раз в сутки**. WireGuard резолвит endpoint
**только один раз при старте** и сам DNS не перечитывает — после ротации все пуши падают
с `dial tcp 192.168.178.45:9000: i/o timeout`, и дисплей «застывает» на последнем
долетевшем кадре. Чтобы туннель следовал за новым адресом, скрипт
[`deploy/wg-reresolve-wg0.sh`](./deploy/wg-reresolve-wg0.sh) каждые 2 минуты
переразрешает endpoint и обновляет его через `wg set`. Скрипт **предпочитает IPv4
(A-запись)**: сам `wg` берёт AAAA первым, и тогда туннель зависит от IPv6 самого
сервера — после перезагрузки 2026-10-22 он сломался (не тот шлюз в netplan), и прибор
сутки был недоступен, хотя по IPv4 handshake проходил за секунду. Нет A-записи → фолбэк
на имя, как раньше.

Установка скрипта и таймера:

```bash
# из каталога deploy/ репозитория
sudo install -m 0755 -o root -g root wg-reresolve-wg0.sh /usr/local/sbin/wg-reresolve-wg0.sh
sudo install -m 0644 wg-reresolve.service /etc/systemd/system/wg-reresolve.service
sudo install -m 0644 wg-reresolve.timer   /etc/systemd/system/wg-reresolve.timer
sudo systemctl daemon-reload
sudo systemctl enable --now wg-reresolve.timer

# проверка
systemctl list-timers wg-reresolve.timer   # таймер активен, next ≈ +2 мин
sudo systemctl start wg-reresolve.service   # прогон вручную
journalctl -u wg-reresolve.service -n 5     # без ошибок = endpoint обновлён
```

> ⚠️ Скрипт извлекает публичный ключ пира через `sed 's/^[^=]*=…//'` (а **не** жадным
> `.*=`): base64-ключ заканчивается на `=`, и жадный вариант сжирал бы весь ключ →
> пустой peer → скрипт молча превращался в no-op, а туннель умирал при первой же
> ротации IPv6. Ошибки `wg set` не глушатся и видны в journald.

### 3. Диагностика и ручное восстановление

```bash
sudo wg show wg0                 # старый handshake + «много sent / мало received» = туннель лёг
ping -c3 192.168.178.45          # 100% потерь = устройство недоступно через туннель
sudo systemctl restart wg-quick@wg0   # мгновенный фикс: перерезолвить endpoint вручную
journalctl -u clock -n 50        # таймауты пуша на стороне сервиса
ping -6 -c2 google.com           # IPv6 сервера жив? (шлюз Contabo — fe80::1, см. netplan)
```

## Статус

- [x] MCP-сервер установлен, собран, зарегистрирован.
- [x] Связь с устройством проверена.
- [x] API и возможности изучены, снимки устройства сохранены в `reference/`.
- [x] Выбран режим авторизации Freedom24: полная сессия без торговых команд (см. выше).
- [x] Проверено: pull на Times Frame не работает → выбран **push рендереной картинки**.
- [x] Решена топология: Contabo (Go) + WireGuard через FRITZ!Box 7690.
- [x] Проверено на устройстве: **анимация** возможна (animated WebP как **элемент** NET_PIC
  в бандле; фоном — статика); **живые часы** — нативным слоем `disp 4`.
- [x] Рендерер картинки 800×1280 (часы-оверлей + погода + курсы + цитата + Freedom24).
- [x] Интеграция Freedom24 (полная сессия, только чтение), погоды, курсов, цитаты.
- [x] WireGuard FRITZ!Box ↔ Contabo + деплой Go-сервиса на Contabo (GitHub Actions).
- [x] Исправления технического аудита — см. [`AUDIT_REMEDIATION.md`](./AUDIT_REMEDIATION.md).

## Ссылки

- MCP-сервер: <https://github.com/DivoomDevelop/mcp-divoom-lan>
- Визуальный редактор циферблатов: <https://divoomdevelop.github.io/divoom-watchface-visual-editor_v2/>
- Freedom24 Tradernet API: <https://freedom24.com/tradernet-api>
