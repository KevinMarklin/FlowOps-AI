# Каналы связи

Страница: `/settings/connections`. Управление доступно администратору организации (требуются права `integrations_manage` или `settings_manage` и CSRF).

Все реквизиты каналов хранятся per-tenant в таблице `workspace_channel_connections`. Секреты (`bot_token`, `webhook_secret`, `smtp_password`, `imap_password`) шифруются AES-256-GCM с привязкой к `(tenant_id, channel_type)` через `FLOWOPS_MASTER_SECRET_KEY`. GET-эндпоинты никогда не возвращают сырые токены или пароли — только флаги (`has_bot_token`, `has_webhook_secret`, `has_smtp_password`, `has_imap_password`) и безопасную подсказку последних 4 символов. При сохранении настроек с пустым полем секрета ранее сохранённый секрет остаётся без изменений.

## Telegram и MAX

Для каждой организации можно выбрать режим доставки:

- **Webhook (HTTPS)** — входящие события приходят на персональный URL `POST /api/v1/webhooks/telegram/{channel_id}` или `POST /api/v1/webhooks/max/{channel_id}`. Сервер проверяет, что канал включён, организация не приостановлена (`workspaces.status != 'suspended'`), и сверяет секретный заголовок (`X-Telegram-Bot-Api-Secret-Token` / `X-Max-Bot-Api-Secret`) за постоянное время. При проверке подключения можно автоматически зарегистрировать webhook у провайдера.
- **Polling** — фоновый поллер внутри `ChannelManager` (удобно для локальной разработки и On-Premise за NAT без публичного HTTPS). При сохранении, смене режима или отключении канала воркер горячо перезапускается или останавливается без рестарта сервера.

Кнопка «Проверить подключение» обращается к `getMe` / `/me` с таймаутом не более 10 секунд, сохраняет статус (`connected` / `error`), время последней проверки и автоматически заполняет `bot_username` (используется в QR-диплинках объектов `/start asset_<id>`).

## Почта (IMAP/SMTP)

Укажите серверы IMAP и SMTP, учётную запись, пароль приложения, адрес отправителя (`From`) и папку IMAP (по умолчанию `INBOX`). Перед подключением хосты проверяются на запрет loopback, частных, link-local и cloud-metadata IP. Исходящие ответы операторов и одноразовые 6-значные коды `email_domain_otp` используют per-tenant SMTP организации; при отсутствии сохранённой записи в БД для демо/legacy-режима сохраняется безопасный fallback на глобальный `.env`.

## Мониторинг и обработка

Агрегированное состояние каналов (сколько подключено, сколько с ошибкой и последний очищенный текст ошибки без секретов и ПДн) отображается также в Суперадминке платформы (`GET /platform-admin/api/health`).

API: `GET /api/v1/channels`, `PUT /api/v1/channels/{type}`, `POST /api/v1/channels/{type}/test`, `DELETE /api/v1/channels/{type}`, `POST /api/v1/webhooks/telegram/{channel_id}`, `POST /api/v1/webhooks/max/{channel_id}` (а также совместимые маршруты `/api/v1/settings/channels`).
