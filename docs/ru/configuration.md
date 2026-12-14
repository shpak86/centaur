# Конфигурация

[English](../configuration.md) | Русский

Оба бинарника принимают путь к JSON-конфигу флагом `-config`:

- gateway — по умолчанию `/etc/centaur/gateway.json`;
- коннектор — по умолчанию `/etc/centaur/connector.json`.

Конфиги по умолчанию лежат в репозитории:
[`deployment/packaging/config/gateway.json`](../../deployment/packaging/config/gateway.json) и
[`deployment/packaging/config/connector.json`](../../deployment/packaging/config/connector.json);
в релизном архиве они называются `config/gateway.json` и `config/connector.json`
и устанавливаются в `/etc/centaur`. Варианты для контейнеров — в
[`deployment/docker/config`](../../deployment/docker/config), см. [`docker.md`](docker.md).
Коннектору файл вообще не обязателен: он стартует с одной консолью, а настроить
его можно из веб-морды — см. [`quickstart.md`](quickstart.md).

## Сводка

Одна таблица на оба бинарника — чтобы увидеть картину целиком, не переключаясь
между сторонами:

| Сторона | Поле | Смысл |
| --- | --- | --- |
| gateway | `proxy.address` | listen-адрес клиентского HTTP-прокси |
| gateway | `proxy.responseIdleTimeout` | idle-таймаут чтения ответа из туннеля; Go-длительность, по умолчанию `60s` |
| gateway | `metrics.address` | listen-адрес HTTP-сервера метрик (`GET /metrics`) |
| gateway | `pool.address` | listen-адрес TCP-сервера пула (сюда приходят туннели) |
| gateway | `pool.apiAddress` | listen-адрес HTTP API пула; **без схемы** |
| gateway | `pool.keys` | API-ключи коннекторов, которым разрешена регистрация |
| connector | `web.address` | listen-адрес веб-консоли управления (`host:port`, без схемы); необязательно |
| connector | `pool.address` | хост gateway (имя или IP, без порта) |
| connector | `pool.tunnelPort` | порт TCP-туннелей gateway; по умолчанию `18181` |
| connector | `pool.apiPort` | порт HTTP API пула gateway; по умолчанию `18182` |
| connector | `pool.key` | API-ключ коннектора — должен быть в `pool.keys` gateway |
| connector | `pool.tunnels` | сколько туннелей держать одновременно (`> 0`) |
| connector | `target.address` | URL локального inference-бэкенда (Ollama или OpenAI-совместимый) |
| connector | `target.models` | модели, которые коннектор объявляет gateway (их же отдают `GET /api/tags` и `GET /v1/models`) |
| connector | `target.responseHeaderTimeout` | сколько ждать первый байт ответа от бэкенда; Go-длительность, по умолчанию `30s` |

Дальше — те же поля с типами и деталями по каждой стороне отдельно.

## Gateway

```json
{
  "logger":  { "level": "info" },
  "proxy":   { "address": "127.0.0.1:18180", "responseIdleTimeout": "10m" },
  "metrics": { "address": "127.0.0.1:18183" },
  "pool": {
    "address": "127.0.0.1:18181",
    "apiAddress": "127.0.0.1:18182",
    "keys": ["<api-key-1>", "<api-key-2>"]
  }
}
```

| Поле | Тип | Смысл |
| --- | --- | --- |
| `logger.level` | string | уровень логов: `debug`, `info`, `warn`, `error` |
| `proxy.address` | `host:port` | listen-адрес клиентского HTTP-прокси |
| `proxy.responseIdleTimeout` | длительность | idle-таймаут чтения ответа из туннеля, Go-длительность (например `90s` или `10m`); по умолчанию `60s`. Поднимайте выше `target.responseHeaderTimeout` для медленных не-стриминговых бэкендов (см. «Общие замечания») |
| `metrics.address` | `host:port` | listen-адрес HTTP-сервера метрик; **без схемы**, отдельный от `proxy.address` |
| `pool.address` | `host:port` | listen-адрес TCP-сервера пула (сюда приходят туннели) |
| `pool.apiAddress` | `host:port` | listen-адрес HTTP API пула (сюда приходят регистрации); **без схемы** |
| `pool.keys` | `[]string` | допустимые API-ключи коннекторов |

## Connector

```json
{
  "logger": { "level": "info" },
  "web":    { "address": "127.0.0.1:18184" },
  "pool": {
    "address": "127.0.0.1",
    "tunnelPort": 18181,
    "apiPort": 18182,
    "key": "<api-key>",
    "tunnels": 4
  },
  "target": {
    "address": "http://127.0.0.1:11434",
    "models": ["llama3:8b", "qwen2.5-coder:7b"],
    "responseHeaderTimeout": "5m"
  }
}
```

| Поле | Тип | Смысл |
| --- | --- | --- |
| `logger.level` | string | уровень логов: `debug`, `info`, `warn`, `error` |
| `web.address` | `host:port` | listen-адрес веб-консоли управления; **без схемы**. Необязательно: флаг `-web` имеет приоритет, а если пусто и там и там — консоль слушает `127.0.0.1:18184`. Изменение вступает в силу после перезапуска коннектора |
| `pool.address` | string | хост gateway (имя или IP-литерал, без порта и схемы) |
| `pool.tunnelPort` | int | порт TCP-туннелей gateway — порт `pool.address` на gateway. Необязательно: пусто означает значение по умолчанию `18181` |
| `pool.apiPort` | int | порт HTTP API пула gateway — порт `pool.apiAddress` на gateway. Необязательно: пусто означает значение по умолчанию `18182` |
| `pool.key` | string | API-ключ коннектора; должен входить в `pool.keys` gateway |
| `pool.tunnels` | int | сколько туннелей держать одновременно; должно быть `> 0` |
| `target.address` | URL | URL локального inference-бэкенда: Ollama или OpenAI-совместимый сервер |
| `target.models` | `[]string` | модели, которые коннектор объявляет и по которым маршрутизируется; их объединение gateway отдаёт через `GET /api/tags` и `GET /v1/models` |
| `target.responseHeaderTimeout` | длительность | сколько коннектор ждёт первый байт ответа от бэкенда, Go-длительность (например `5m` или `300s`); по умолчанию `30s`. Поднимайте для медленных моделей, когда клиенты шлют `stream:false` (см. «Общие замечания») |

## Общие замечания

- `pool.*` на двух сторонах означает разное: gateway **слушает** на
  `pool.address`/`pool.apiAddress` (оба — `host:port`), коннектор **ходит** к
  gateway по `pool.address` (только хост) вместе с `pool.tunnelPort` и `pool.apiPort`.
- Адреса туннеля и API коннектор собирает сам (`pool.address` плюс
  `pool.tunnelPort`/`pool.apiPort`), поэтому его `pool.address` — хост без порта и
  без схемы (IPv6-литерал можно и в скобках, и без них). У gateway
  `pool.address`/`pool.apiAddress` — это listen-адреса (`host:port`, без схемы).
  Оба бинарника проверяют это при старте и падают с внятной ошибкой, поэтому
  молча скопировать конфиг с одной стороны на другую не получится: если вставить
  `pool.address` gateway (`host:port`) в коннектор, он ответит
  `pool.address must be a host without a port like 127.0.0.1, got "127.0.0.1:18181" ...`,
  а не упадёт позже с ошибкой клиента `invalid port ":18181:18182" after host`.
- `pool.tunnelPort`/`pool.apiPort` у коннектора необязательны: пустое значение
  (или `0`) означает стандартные порты gateway `18181`/`18182` — те же, что в
  поставляемых конфигах. Консоль подставляет их сама, поэтому обычно достаточно
  указать `pool.address` и `pool.key` (и `pool.tunnels`).
- `pool.key` коннектора должен точно совпадать с одним из `pool.keys` gateway,
  иначе регистрация вернёт `403 Forbidden`, а коннектор будет переподключаться
  каждую секунду (туннелей будет 0).
- `target.models` должны соответствовать моделям, реально доступным в локальном
  бэкенде:
  маршрутизация идёт по имени модели из тела запроса. Объединение `target.models`
  всех коннекторов gateway отдаёт через `GET /api/tags` и `GET /v1/models`
  (см. [`api.md`](api.md)).
- Коннектор дополнительно поднимает небольшую веб-консоль управления на
  `web.address` (по умолчанию loopback) для правки конфига на ходу,
  start/stop и статуса. Она не зависит от конфига туннеля: если файл
  конфига отсутствует или заполнен не полностью, коннектор всё равно
  запускается и отдаёт только консоль, а туннель поднимается уже из неё, после
  того как нужные поля заполнены; **Start** сохраняет форму, запускает клиент и
  записывает значения обратно в файл конфига, так что одной консоли достаточно,
  чтобы его создать. Как достучаться до консоли в каждом варианте
  развёртывания — см. [`systemd.md`](systemd.md) и [`docker.md`](docker.md).
- Два таймаута работают в паре. `target.responseHeaderTimeout` (коннектор) ограничивает
  ожидание первого байта ответа от бэкенда, а `proxy.responseIdleTimeout` (gateway) —
  ожидание любого байта от коннектора. При `stream:false` бэкенд не отдаёт ничего, пока
  не завершится вся генерация, поэтому медленная модель может привести к `502` у клиента,
  хотя бэкенд исправен. Поднимайте оба значения и держите `proxy.responseIdleTimeout`
  выше `target.responseHeaderTimeout` — иначе первым сдаётся gateway. Именно поэтому в
  поставляемых конфигах стоят `5m`/`10m`. Обычно надёжнее отправлять запросы со
  `stream:true`: бэкенд сразу отдаёт заголовки, и долгая генерация не обрывается.
