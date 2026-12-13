# SOCKS5 через SSH

Контейнер создаёт SOCKS5-прокси через динамическую переадресацию OpenSSH (`ssh -D`). На сервере достаточно работающего SSH с разрешённой TCP-переадресацией. По умолчанию прокси доступен на вашем компьютере по адресу `127.0.0.1:1080`.

## Учётная запись на Ubuntu

Скрипт [setup-proxy-user.sh](scripts/setup-proxy-user.sh) создаёт пользователя `proxy-user` для локальной TCP-переадресации OpenSSH (`ssh -D` и `ssh -L`). OpenSSH запрещает для него оболочку, выполнение команд, SFTP и обратную переадресацию. Параметр `MaxSessions 0` закрывает каналы SSH-сессий, сохраняя каналы переадресации. [Документация OpenSSH](https://man.openbsd.org/sshd_config#MaxSessions)

На Ubuntu с работающим `openssh-server` запустите скрипт из корня проекта.

```bash
sudo bash scripts/setup-proxy-user.sh
```

Когда появится запрос «Введите публичный ключ», вставьте содержимое файла `.pub` одной строкой и нажмите Enter. Чтобы прочитать ключ из файла без запроса, выполните `sudo bash scripts/setup-proxy-user.sh < client.pub`.

Если на сервере нет копии проекта, скачайте скрипт с GitHub и запустите его отдельно.

```bash
curl -fsSL https://raw.githubusercontent.com/ilya-muhortov/ondemand-ssh-socks/refs/heads/main/scripts/setup-proxy-user.sh -o setup-proxy-user.sh
sudo bash setup-proxy-user.sh
```

Либо одной командой через process substitution — stdin остаётся свободным для ключа:

```bash
sudo bash <(curl -fsSL https://raw.githubusercontent.com/ilya-muhortov/ondemand-ssh-socks/refs/heads/main/scripts/setup-proxy-user.sh) < client.pub
```

Для запуска с компьютера, где лежит публичный ключ, можно скопировать скрипт и передать ключ через SSH. Пример для административной учётной записи, которой разрешён `sudo -n`:

```bash
scp scripts/setup-proxy-user.sh admin@server.example.com:setup-proxy-user.sh
ssh admin@server.example.com 'sudo -n bash ./setup-proxy-user.sh' < ~/.ssh/id_ed25519.pub
```

Укажите **`SSH_USER=proxy-user`** в настройках контейнера. В `SSH_KEY_PATH` укажите соответствующий закрытый ключ на стороне клиента. Скрипт проверяет конфигурацию `sshd`, перечитывает её и добавляет ключ в `/home/proxy-user/.ssh/authorized_keys`. Повторный запуск с тем же ключом сохраняет одну запись, а с другим публичным ключом добавляет ещё одну.

Если `sshd` пропускает файл из `sshd_config.d`, скрипт проверяет копию основного конфига с явным `Include` для `proxy-user` и устанавливает её после проверки. При конфликте с более ранним правилом `Match` скрипт выводит ожидаемое и действующее значения. При ошибке перечитывания восстанавливает прежние файлы.

## Сборка

Для локального Docker выполните `task build` из корня проекта. Образ получит тег `socks-proxy-socks:latest`. Для сборки достаточно Docker и [Task](https://taskfile.dev/).

### MikroTik RouterOS

Проверьте архитектуру командой `/system/resource/print` на роутере. На компьютере с Docker Buildx выполните команду для вашей модели.

| Платформа роутера | Команда на компьютере | Файл для переноса |
| --- | --- | --- |
| ARM64 | `task mikrotik` | `dist/socks-proxy-arm64.tar` |
| ARM 32-bit с ARMv7 | `task mikrotik ARCH=arm/v7` | `dist/socks-proxy-arm-v7.tar` |
| CHR или x86-64 | `task mikrotik ARCH=amd64` | `dist/socks-proxy-amd64.tar` |

Для hEX Refresh с CPU EN7562CT требуется образ ARMv5. Среди вариантов сборки для этого проекта его нет. [Требования MikroTik к контейнерам](https://help.mikrotik.com/docs/spaces/ROS/pages/84901929/Container)

1. Загрузите выбранный `.tar` на диск роутера через **WinBox → Files**. Ниже пример для ARM64, диска `disk1` и заранее настроенного интерфейса `veth1` с доступом к SSH-серверу. В RouterOS должен быть установлен пакет `container` и включён режим контейнеров.
2. Загрузите закрытый ключ в `disk1/socks-secrets/ssh_key` с правами `0600`. Создайте каталог `disk1/socks-state` на постоянном диске для автоматически сохранённых ключей серверов.
3. В терминале RouterOS укажите адрес SSH-сервера и импортируйте образ. По умолчанию логин — `proxy-user`, порт — `22`. Для других значений добавьте `SSH_USER` и `SSH_PORT` в список `SOCKS_ENV`. Если ключ называется иначе, укажите его путь **внутри контейнера** в `SSH_KEY_PATH`, например `/run/secrets/id_ed25519`. В новых версиях RouterOS entrypoint из образа не подхватывается автоматически — задайте `entrypoint=/usr/local/bin/socks-proxy` явно.

```routeros
/container/mounts/add list=SOCKS_KEYS src=disk1/socks-secrets dst=/run/secrets
/container/mounts/add list=SOCKS_STATE src=disk1/socks-state dst=/var/lib/socks-proxy
/container/envs/add list=SOCKS_ENV key=SSH_HOST value="server.example.com"
/container/add name=socks-proxy file=disk1/socks-proxy-arm64.tar interface=veth1 root-dir=disk1/socks-root entrypoint=/usr/local/bin/socks-proxy mountlists=SOCKS_KEYS,SOCKS_STATE envlist=SOCKS_ENV start-on-boot=yes auto-restart-interval=5s logging=yes
```

Когда импорт завершится и `/container/print` покажет `stopped`, выполните `/container/start [find where name="socks-proxy"]`. В приложении укажите IP-адрес `veth1` и порт `1080`. Ограничьте доступ к этому порту доверенными клиентами в правилах firewall роутера, поскольку SOCKS5 принимает подключения без пароля. [Настройка сети и импорт образов в RouterOS](https://help.mikrotik.com/docs/spaces/ROS/pages/84901929/Container)

### Home setup

Пример конкретной домашней установки: образ лежит на `usb1`, контейнер `socks-proxy-1` подключён к интерфейсу `veth2` и использует отдельные списки монтирований и переменных (`SOCKS_PROXY_KEYS`, `SOCKS_PROXY_STATE_1`, `ENV_SOCKS_PROXY_1`).

Создать veth-интерфейс для контейнера и добавить его в мост (адрес шлюза — IP моста роутера, обычно `192.168.88.1`):

```routeros
/interface/veth/add name=veth2 address=192.168.88.202/24 gateway=192.168.88.1
/interface/bridge/port/add bridge=bridge interface=veth2
```

Переместить загруженный образ в нужный каталог на диске:

```routeros
/file set socks-proxy.tar name=usb1/images/socks-proxy.tar
```

Создать контейнер:

```routeros
/container/add \
 name=socks-proxy-1 \
 file=usb1/images/socks-proxy.tar \
 interface=veth2 \
 root-dir=usb1/socks-proxy-root-1 \
 entrypoint=/usr/local/bin/socks-proxy \
 mountlists=SOCKS_PROXY_KEYS \
 envlist=ENV_SOCKS_PROXY_1 \
 start-on-boot=yes \
 logging=yes
```

## Запуск

1. Скопируйте пример настроек командой `cp .env.example .env`.
2. В `.env` укажите `SSH_HOST` (адрес конечного SSH-сервера) и `SSH_KEY_PATH` (абсолютный путь к закрытому ключу на компьютере). По умолчанию используются `SSH_USER=socks-proxy` и `SSH_PORT=22`. Оба значения можно переопределить.
3. Для автоматического входа нужен ключ, который SSH может использовать без запроса парольной фразы. Установите права `0600`. Compose монтирует ключ только для чтения.
4. Выполните `docker compose up -d --build`. Если порт 1080 уже занят вашим ручным туннелем, задайте, например, `SOCKS_PORT=1081` и используйте его в приложении.

При первом подключении OpenSSH автоматически доверяет предъявленному ключу сервера и сохраняет его в `known_hosts`. Если впоследствии сервер предъявит другой ключ, соединение будет отклонено. В Compose файл хранится в именованном томе `ssh_state` и сохраняется при пересоздании контейнера. На MikroTik он хранится в `disk1/socks-state`. [Параметр accept-new в OpenSSH](https://man.openbsd.org/ssh_config#StrictHostKeyChecking)

Если в старом `.env` указан `SSH_KNOWN_HOSTS_PATH` или на MikroTik ранее смонтирован `/run/secrets/known_hosts`, контейнер продолжит строго проверять этот файл. Чтобы перейти на автоматическое добавление с сохранением доверенных ключей, перенесите записи в `/var/lib/socks-proxy/known_hosts` на постоянном томе и уберите прежнюю настройку или монтирование файла.

Выберите в приложении **SOCKS5**, адрес **127.0.0.1** и порт из `SOCKS_PORT`. Следующая команда проверяет соединение на порту 1080 и передаёт имя сайта для разрешения через прокси.

```sh
curl --proxy socks5h://127.0.0.1:1080 https://example.org/
```

### Подключение через jump host

Если конечный сервер доступен через промежуточный SSH-сервер, добавьте в `.env` переменную `SSH_JUMP_HOST`. Без неё подключение остаётся прямым. Контейнер подключается к jump host, а тот открывает TCP-соединение с `SSH_HOST` на порту `SSH_PORT`. Трафик SOCKS5 выходит с конечного сервера.

```dotenv
SSH_HOST=server.internal
SSH_JUMP_HOST=bastion.example.com
```

Для [OpenSSH ProxyJump](https://man.openbsd.org/ssh#J) на промежуточном сервере нужна локальная TCP-переадресация к конечному серверу. По умолчанию jump host использует порт `22`, логин из `SSH_USER` и ключ из `SSH_KEY_PATH`. Чтобы задать другие значения, добавьте нужные строки и выполните `docker compose up -d --build`.

```dotenv
SSH_JUMP_PORT=2222
SSH_JUMP_USER=jump-user
SSH_JUMP_KEY_PATH=/Users/ilya/.ssh/id_ed25519_jump
```

OpenSSH проверяет ключи обоих серверов по одному файлу `known_hosts`. При использовании `SSH_KNOWN_HOSTS_PATH` или `/run/secrets/known_hosts` заранее добавьте в файл ключи обоих серверов с учётом их портов.

Для запуска через Task после `task build` достаточно указать `JUMP_HOST`. Параметры `JUMP_PORT`, `JUMP_USER` и `JUMP_KEY` необязательны.

```sh
task run HOST=server.internal JUMP_HOST=bastion.example.com JUMP_USER=jump-user JUMP_PORT=2222 JUMP_KEY=~/.ssh/id_ed25519_jump
```

На MikroTik добавьте переменную в список окружения контейнера до запуска. Для отдельного ключа положите его в смонтированный каталог и укажите в `SSH_JUMP_KEY_PATH` путь внутри контейнера, например `/run/secrets/ssh_jump_key`.

```routeros
/container/envs/add list=SOCKS_ENV key=SSH_JUMP_HOST value="bastion.example.com"
```

## Туннель по требованию

Контейнер сразу слушает порт 1080. Первое TCP-подключение запускает OpenSSH и ждёт готовности туннеля до 10 секунд. Одновременные подключения используют общий туннель. Если SSH-сервер недоступен, ожидающие подключения закрываются. Следующий клиент запускает новую попытку.

После закрытия последнего клиентского соединения начинается отсчёт `IDLE_TIMEOUT` (по умолчанию `10m`). Новое подключение отменяет отсчёт. Открытый WebSocket удерживает SSH даже при отсутствии трафика. По истечении таймера завершается только SSH, а порт 1080 продолжает принимать подключения. Проверки доступности, которые подключаются к этому порту, также будят туннель.

Для Docker Compose задайте `IDLE_TIMEOUT` в `.env` и примените значение командой `docker compose up -d --build`. Для короткой проверки подойдёт `5s`. На MikroTik значение по умолчанию действует сразу. Чтобы изменить его при импорте, добавьте переменную в RouterOS и передайте `envlist=SOCKS_ENV` в команде `/container/add`.

```routeros
/container/envs/add list=SOCKS_ENV key=IDLE_TIMEOUT value="10m"
```

Если действующий SSH-туннель оборвался, текущие соединения приложений закрываются. При молчащем сервере OpenSSH обнаруживает потерю связи примерно за 45 секунд. Клиент может переподключиться к тому же порту. Контейнер создаст новый туннель по этому запросу.

Логи можно смотреть командой `docker compose logs -f socks`. Для остановки выполните `docker compose down`.
