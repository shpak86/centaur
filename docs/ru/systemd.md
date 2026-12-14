# Centaur под systemd

[English](../systemd.md) | Русский

Linux-архивы содержат оба сервиса как системные юниты systemd. Каждый сервис
работает от непривилегированного системного пользователя `centaur` и пишет логи
в journal. По умолчанию ни одному не нужен записываемый каталог на диске;
веб-консоль коннектора может *опционально* сохранять конфиг в `/etc/centaur`
(см. [Веб-консоль управления](#веб-консоль-управления)).

## Установка

Распакованный архив выглядит так:

```
centaur-linux-amd64/
├── bin/centaur-gateway
├── bin/centaur-connector
├── config/gateway.json
├── config/connector.json
└── systemd/
    ├── centaur-gateway.service
    └── centaur-connector.service
```

Раскладываем файлы по стандартным путям, которых ждут юниты:

```sh
# системный пользователь
sudo groupadd --system centaur
sudo useradd --system --gid centaur --no-create-home \
  --home-dir /nonexistent --shell /usr/sbin/nologin centaur

# файлы
sudo install -d -m 0750 -o root -g centaur /etc/centaur
sudo install -m 0755 centaur-linux-amd64/bin/* /usr/local/bin/
sudo install -m 0640 -o root -g centaur centaur-linux-amd64/config/*.json /etc/centaur/
sudo install -m 0644 centaur-linux-amd64/systemd/*.service /etc/systemd/system/
sudo ln -sfn /usr/local/bin/centaur-gateway   /usr/local/bin/cntg
sudo ln -sfn /usr/local/bin/centaur-connector /usr/local/bin/cntc

# конфигурация, затем запуск
sudoedit /etc/centaur/gateway.json     # или connector.json
sudo systemctl daemon-reload
sudo systemctl enable --now centaur-gateway
```

Последовательность со скачиванием и проверкой контрольной суммы — в
[README](../../README.ru.md#установка-из-релиза-linux-systemd).

## Файлы и права

| Путь | Права | Владелец |
| --- | --- | --- |
| `/usr/local/bin/centaur-gateway` | `0755` | `root:root` |
| `/usr/local/bin/centaur-connector` | `0755` | `root:root` |
| `/usr/local/bin/cntg` | симлинк на `centaur-gateway` | `root:root` |
| `/usr/local/bin/cntc` | симлинк на `centaur-connector` | `root:root` |
| `/etc/centaur` | `0750` | `root:centaur` |
| `/etc/centaur/gateway.json` | `0640` | `root:centaur` |
| `/etc/centaur/connector.json` | `0640` | `root:centaur` |
| `/etc/systemd/system/centaur-gateway.service` | `0644` | `root:root` |
| `/etc/systemd/system/centaur-connector.service` | `0644` | `root:root` |

В конфигах лежат ключи пула, поэтому `0640 root:centaur`: читать их могут
только сервис и root. Сами юниты лежат в репозитории в
[`deployment/packaging/systemd`](../../deployment/packaging/systemd) и попадают в linux-архивы.

## Сервисы

### centaur-gateway.service

- `ExecStart=/usr/local/bin/centaur-gateway -config /etc/centaur/gateway.json`;
- стартует после `network-online.target`;
- `Restart=on-failure`, `RestartSec=2s`;
- слушает адреса из конфига: `proxy.address`, `pool.address`,
  `pool.apiAddress`, `metrics.address` (по умолчанию — loopback);
- останавливается по `SIGTERM`; на завершение текущих запросов даётся до 10s,
  `TimeoutStopSec=15s`.

### centaur-connector.service

- `ExecStart=/usr/local/bin/centaur-connector -config /etc/centaur/connector.json`;
- стартует после `network-online.target`;
- `Restart=always`, `RestartSec=5s`: `Serve()` сам не завершается, поэтому любой
  выход стоит перезапустить; при битом конфиге срабатывает лимит запусков
  systemd и цикла перезапусков не будет;
- открывает только исходящие соединения: TCP-туннели к gateway (`pool.address`
  вместе с `pool.tunnelPort`) и HTTP-запросы к HTTP API пула (`pool.address`
  вместе с `pool.apiPort`) и к `target.address`. Входящие порты не нужны;
- дополнительно слушает `web.address` (по умолчанию loopback `127.0.0.1:18184`)
  для веб-консоли управления. Добирайтесь до неё через SSH-форвард (`ssh -L
  18184:127.0.0.1:18184 host`) или привяжите `web.address` к LAN-адресу, если
  хост доверенный.

Оба юнита захарднены под процесс, которому нужны только сеть и journal:

```
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectSystem=strict
ReadWritePaths=/etc/centaur      # только коннектор; см. Веб-консоль управления
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
RestrictAddressFamilies=AF_INET AF_INET6        # gateway — ещё AF_UNIX
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
UMask=0027
LimitNOFILE=65536
```

Из-за `ProtectHome=yes` и `ProtectSystem=strict` бинарник, лежащий вне `/usr`,
`/etc` и `/boot` (например, в `/home` или `/root`), внутри юнита не виден.
Именно поэтому в шагах выше используется `/usr/local/bin`. Если бинарники лежат
в другом каталоге, поправьте `ExecStart` и проверьте, что каталог виден сервису.

## Веб-консоль управления

Коннектор отдаёт небольшую веб-морду (и JSON API) на `web.address` для правки
конфига на ходу, запуска и остановки туннеля и просмотра статуса и
последних строк лога:

```
GET  /                 страница консоли
GET  /api/status       снимок состояния (running, uptime, последняя ошибка)
GET  /api/logs         последние 300 строк лога (?since=<seq>)
GET  /api/config       текущий конфиг
POST /api/config       заменить конфиг
POST /api/start        запустить туннель
POST /api/stop         остановить туннель
POST /api/restart      перезапустить, применив текущий конфиг (кнопки в UI нет,
                       эндпоинт для скриптов)
POST /api/save         сохранить конфиг в файл (консоль делает это при старте
                       коннектора)
GET  /healthz          проверка живости
```

Консоль поднимается даже если файла конфига нет или он битый: тогда коннектор
отдаёт *только* консоль, а туннель вы запускаете уже из неё, заполнив поля.
`-web host:port` переопределяет `web.address`. Этот режим и есть быстрый запуск
без конфига из [`quickstart.md`](quickstart.md) — та же консоль прямо из
релизного бинарника, без юнита и `sudo`.

Панель **Log** внизу страницы показывает последние 300 строк вывода коннектора —
те же JSON-строки, что уходят в stdout и journald, — обновляясь каждые две
секунды; это самый быстрый способ понять, почему не стартовал туннель.
`GET /api/logs?since=<seq>` отдаёт строки после указанного номера. Панель
**Status** несёт бейдж running/stopped рядом с заголовком, а также uptime,
фактические порты пула и последнюю ошибку старта. **Start** и **Stop** следуют
за этим снимком: пока клиент запущен, Start неактивна, пока остановлен — Stop,
поэтому кликабельна только та кнопка, которая что-то меняет. **Start** — ещё и
единственное место, откуда читается форма (отдельной Apply нет): её значения
сохраняются, запускаются и записываются в `-config` за один шаг. Иконка в шапке
страницы переводит её между светлой (по умолчанию) и тёмной палитрой; выбор
хранится в `localStorage` браузера (`centaur-theme`) и применяется ещё до первой
отрисовки при следующем визите. Поле **Address** у Gateway
принимает только хост: порты задаются отдельными полями, поэтому схема или порт,
вставленные сюда (например, `pool.address` самого Gateway), отсекаются до того,
как значение попадёт в коннектор. Ключ пула (**Key**) показывается открытым
текстом, без маскировки: обрезанная вставка иначе всплывает только как `403` от
gateway, поэтому считайте консоль носителем секрета и держите `web.address` на
loopback (значение по умолчанию) или за собственной защитой.

`POST /api/save` пишет обратно в `-config`, и консоль делает это при **Start**.
Неудачная запись старту не мешает: коннектор работает со значениями из формы,
консоль предупреждает, что конфиг не сохранён, а в панели Status горит
`Unsaved: yes`, пока файл не будет записан. При `ProtectSystem=strict` юнит уже
содержит `ReadWritePaths=/etc/centaur`, но каталог `/etc/centaur` по умолчанию
`0750 root:centaur`, поэтому пользователь `centaur` не может создать там файл.
Чтобы включить сохранение:

```sh
sudo chmod g+w /etc/centaur      # 0770 root:centaur
```

Сохранённый файл пишется атомарно и в итоге принадлежит `centaur` (режим
`0600`) — ключ пула всё равно читают только сервис и root. Пропустите этот шаг,
если предпочитаете править `connector.json` через `sudoedit`: тогда консоль
по-прежнему запускает туннель с вашими значениями, просто не может их
сохранить.

## Конфигурация

Gateway нужен как минимум `pool.keys`; коннектор должен использовать один из
этих ключей и знать адреса gateway и Ollama:

```json
{
  "pool": {
    "address": "gateway.lan",
    "tunnelPort": 18181,
    "apiPort": 18182,
    "key": "connector-key",
    "tunnels": 2
  },
  "target": {
    "address": "http://127.0.0.1:11434",
    "models": ["llama3.2:1b"]
  }
}
```

Ключ-заглушка `connector-key` работает, только если такой же ключ есть в
`pool.keys` на gateway. Иначе коннектор пишет в лог ошибку авторизации, и пул
остаётся пустым. Все поля описаны в [`configuration.md`](configuration.md).

## Эксплуатация

```sh
systemctl status centaur-gateway
journalctl -u centaur-gateway -f
sudo systemctl restart centaur-gateway
sudo systemctl stop centaur-gateway

# алиасы по умолчанию читают /etc/centaur/*.json
cntg -h
cntc -h
```

Логи — JSON-строки; `journalctl -u <unit> -o cat` показывает их без префикса
journald.

## Обновление

Распакуйте новый архив и замените бинарники и юниты; конфигурация в
`/etc/centaur` сохраняется:

```sh
sudo systemctl stop centaur-gateway centaur-connector
sudo install -m 0755 centaur-linux-amd64/bin/* /usr/local/bin/
sudo install -m 0644 centaur-linux-amd64/systemd/*.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl start centaur-gateway centaur-connector
```

Сравните `config/*.json` из архива с установленными файлами и перенесите новые
поля вручную: в установленной конфигурации лежат ключи пула, поэтому
автоматически она не перезаписывается.

## Удаление

```sh
sudo systemctl disable --now centaur-gateway centaur-connector
sudo rm -f /etc/systemd/system/centaur-gateway.service \
           /etc/systemd/system/centaur-connector.service
sudo systemctl daemon-reload
sudo rm -f /usr/local/bin/centaur-gateway /usr/local/bin/centaur-connector \
           /usr/local/bin/cntg /usr/local/bin/cntc
sudo rm -rf /etc/centaur
sudo userdel centaur && sudo groupdel centaur
```

## Диагностика

| Симптом | Причина |
| --- | --- |
| `status=203/EXEC` | в `ExecStart` путь к отсутствующему бинарнику; если бинарники лежат вне `/usr`, нужно править юнит |
| `status=226/NAMESPACE` | бинарник лежит в `/home` или `/root`, а `ProtectHome=yes` их скрывает |
| `status=1` сразу после старта | конфиг отсутствует или некорректен, смотрите `journalctl -u <unit>` |
| в логе коннектора `403` | `pool.key` отсутствует в `pool.keys` на gateway |
| в консоли «сохранить в файл» падает | `/etc/centaur` недоступен на запись для `centaur` (`chmod g+w /etc/centaur`) |
| ответы `503` | в пуле нет туннелей: коннектор лежит или мал `pool.tunnels` |
| ответы `502` | туннель умер посреди запроса (обрыв без FIN/RST) |

