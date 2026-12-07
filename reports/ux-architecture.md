# Утверждённая информационная архитектура FlowOps AI

> Статус: **утверждена пользователем** · Основа: аудит `@ux-architect.md`, [DESIGN.md](../DESIGN.md), [PRODUCT.md](../PRODUCT.md).

## 1. Принятые решения

1. **Настройки (гибридный подход):**
   - На этапе 1 выполняется перегруппировка меню в 4 подгруппы (**Организация**, **Обслуживание**, **ИИ**, **Интеграции**) и настраиваются алиасы в [web/routes.js](../web/routes.js) без изменения существующих экранов и `data-settings-section`.
   - Глубокое объединение дублирующихся сущностей («SLA и эскалации», «Команда и роли») выполняется на этапе 4 с сохранением гранулярной проверки прав из `canTab` и `data-governance-permission` для каждой подсекции.
2. **Калькулятор эффекта (ROI):**
   - Выносится на этапе 3 на отдельную вкладку **«Эффект пилота»**, чтобы на вкладке **«Обзор»** не смешивать измеренные метрики (например, Deflection) со сценарной экономией (`DESIGN.md`).
   - На первом экране «Обзора» сохраняется компактный тизер-переход `Открыть расчёт эффекта (ROI) →` для демонстраций.
3. **Локализация названий:**
   - В навигации и заголовках используются русские названия: **ИИ-ассистент**, **Оценка качества ИИ**, **Теневой режим**.
   - Англоязычные термины (AI Analyst, AI Evaluation, Shadow Mode, Deflection Rate, Origin, Scope) допускаются только внутри подсказок `ⓘ` (`popover`) и в технических полях раздела API-ключей.
4. **Роль «Сотрудник»:**
   - Боковая панель убрана на десктопе (`> 900px`): вместо неё используется компактная верхняя горизонтальная навигация для двух разделов — **«Помощь в работе»** и **«Мои задачи»**.
   - На экранах `≤ 900px` сохраняется поведение мобильного меню и закрытие по `Escape` в [web/navigation.js](../web/navigation.js).
5. **Хранение схемы:** этот документ (`reports/ux-architecture.md`) является источником правды для этапов 1–8.

---

## 2. Схема навигации и шапки

### 2.1 Шапка (`.topbar`)

- Логотип и название бренда (`FlowOps AI — Служба поддержки`).
- Быстрые действия справа:
  - `#demo-role-switcher` — переключатель демо-ролей (если включён демо-режим).
  - `#topbar-new-request` (`+ Создать обращение`) — быстрый переход в подачу обращения (видим администратору и оператору).
  - `#topbar-notifications` (колокольчик «Уведомления SLA» с бейджем `#topbar-notifications-badge`) — видим ролям с доступом `notifications`.
  - Индикаторы каналов (`#channel-indicators`) и статус API (`#api-dot`, `#api-status`).
  - Кнопка профиля `#open-user-settings`: объединяет имя (`#user-name-label`), роль (`#role-label`) и иконку настроек; название организации (`#workspace-name-label`) отображается внутри диалога профиля `#user-settings`.

### 2.2 Дерево боковой навигации (по ролям)

```mermaid
flowchart LR
  subgraph TOP["Шапка"]
    A1["+ Создать обращение"]
    A2["🔔 Уведомления SLA"]
    A3["Профиль: имя, роль, организация, тема, выход"]
  end
  subgraph W["Работа"]
    W1["Помощь в работе / Мои обращения"]
    W2["Очередь обращений"]
    W3["Задачи и согласования / Мои задачи"]
    W4["Массовые инциденты"]
    W5["Уведомления SLA (мобильное меню)"]
  end
  subgraph AN["Аналитика"]
    AN1["Обзор"]
    AN2["Процессы"]
    AN3["Оптимизация"]
    AN4["Цифровой двойник"]
    AN5["Отчёты"]
    AN6["ИИ-ассистент"]
  end
  subgraph KB["Знания"]
    KB1["База знаний"]
    KB2["Импорт регламентов"]
  end
  subgraph S["Настройки (4 подгруппы)"]
    S1["Организация"]
    S2["Обслуживание"]
    S3["ИИ"]
    S4["Интеграции"]
  end
```

### 2.3 Подгруппы настроек (Этап 1 — перегруппировка; Этап 4 — объединение дублей)

| Подгруппа | Пункты в меню (Этап 1) | Текущий `data-tab` / `panel` | Дальнейшее объединение (Этап 4) |
|---|---|---|---|
| **Организация** | Организация и SLA · Структура организации · Команда и доступы · Объекты и QR-коды | `platform`, `structure`, `admin`, `assets` | Единый раздел «Команда и роли» (участники, роли, аудит); профиль и календарь отдельно от нормативов SLA |
| **Обслуживание** | Права и процессы · Бизнес-процессы | `governance`, `workflows` | Единый раздел «SLA и эскалации»; вынесение формы, маршрутизации и причин закрытия из аккордеонов |
| **ИИ** | Отделы и общение · Проверка ответов · Оценка качества ИИ · Теневой режим | `builder/communication`, `builder/preview`, `builder/evaluation`, `builder/shadow` | Объединение режима ИИ (`governance`) со стилем, проверкой ответов и оценкой по обратной связи |
| **Интеграции** | Каналы связи · Виджет сайта · API-ключи · Подключение 1С · Проверка API | `builder/connections`, `builder/widget`, `builder/api`, `one-c`, `channels` | Сохраняются в одной группе; шаги настройки и тест подключения |

---

## 3. Карта маршрутов и алиасов

Все существующие канонические URL сохраняются. Алиасы в [web/routes.js](../web/routes.js) и [cmd/server/routes.go](../cmd/server/routes.go) позволяют открывать разделы по новой сгруппированной структуре и резолвятся в канонические экраны с сохранением проверок `canTab`:

| Новый URL (алиас) | Канонический путь | Экран (`tab` / `panel`) |
|---|---|---|
| `/analytics/overview` | `/analytics` | `analytics` |
| `/analytics/roi` | `/analytics` | `analytics` |
| `/analytics/optimization` | `/optimization` | `optimization` |
| `/analytics/digital-twin` | `/digital-twin` | `digital-twin` |
| `/analytics/reports` | `/reports` | `reports` |
| `/knowledge` | `/settings/knowledge` | `knowledge-review` |
| `/knowledge/import` | `/settings/import` | `builder` / `import` |
| `/settings/org/profile` | `/settings/organization` | `platform` |
| `/settings/org/structure` | `/settings/structure` | `structure` |
| `/settings/org/team` | `/administration` | `admin` |
| `/settings/org/assets` | `/settings/assets` | `assets` |
| `/settings/service/governance` | `/settings/governance` | `governance` |
| `/settings/service/sla` | `/settings/governance` | `governance` |
| `/settings/service/workflows` | `/settings/workflows` | `workflows` |
| `/settings/ai/communication` | `/settings/communication` | `builder` / `communication` |
| `/settings/ai/preview` | `/settings/preview` | `builder` / `preview` |
| `/settings/ai/evaluation` | `/settings/evaluation` | `builder` / `evaluation` |
| `/settings/ai/shadow` | `/settings/shadow` | `builder` / `shadow` |
| `/settings/integrations/channels` | `/settings/connections` | `builder` / `connections` |
| `/settings/integrations/widget` | `/settings/widget` | `builder` / `widget` |
| `/settings/integrations/api` | `/settings/api` | `builder` / `api` |
| `/settings/integrations/1c` | `/settings/1c` | `one-c` |
| `/settings/integrations/api-check` | `/settings/api-check` | `channels` |

---

## 4. Общие компоненты разгрузки (Этап 2)

Реализуются в [web/ui-components.js](../web/ui-components.js) и [web/refresh.css](../web/refresh.css) с поддержкой светлой и тёмной темы (`html[data-theme=dark]`):

1. **Шапка страницы (`.page-heading` + `.page-heading-actions` + `.lede` до `65ch`)**: единая иерархия `h1`, действия справа, одно основное действие.
2. **Подсказка-поповер `ⓘ` (`.info-trigger` + `.info-popover`)**: нативный атрибут `popover` для дисклеймеров, методик расчёта и англоязычных терминов с сохранением `Escape` и клика вне окна.
3. **Вкладки внутри страницы (`[data-ui-tabs]`, `.page-tabs`)**: доступное переключение клавишами `ArrowLeft` / `ArrowRight` / `Home` / `End`, опциональная привязка к URL.
4. **Выдвижная панель (`<dialog class="ui-drawer">`)**: боковая панель справа (на мобилке — на всю ширину) для редакторов и расширенных фильтров без потери контекста списка.
5. **Липкая панель сохранения (`.sticky-save-bar`) и липкое оглавление (`.sticky-toc`)**: для длинных форм и настроек с автоматическим отслеживанием активной секции.

---

## 5. План поэтапного рефакторинга (Этапы 1–8)

| Этап | Фокус | Ключевые файлы |
|---|---|---|
| **1. Оболочка** | Шапка (профиль, колокольчик, `+ Создать обращение`), 4 группы навигации, 4 подгруппы настроек, русские названия, компактная верхняя панель сотрудника, алиасы маршрутов | `web/index.html`, `web/routes.js`, `web/app.js`, `web/refresh.css`, `cmd/server/routes.go` |
| **2. Общие компоненты** | `.page-heading-actions`, `.info-popover` (`ⓘ`), `.page-tabs`, `dialog.ui-drawer`, `.sticky-toc`, `.sticky-save-bar` | `web/ui-components.js`, `web/refresh.css`, `web/index.html` |
| **3. Аналитика** | Вынос ROI-калькулятора во вкладку «Эффект пилота» с тизером на «Обзоре», перенос фильтров вверх (с выдвижной панелью расширенных фильтров), методики в `ⓘ`-поповер | `web/index.html`, `web/analytics.js`, `web/dashboards.js`, `web/wow.js` |
| **4. Настройки** | Объединение дублей («SLA и эскалации», «Команда и роли») с сохранением `canTab` и `data-governance-permission`, липкие оглавления и панели сохранения | `web/index.html`, `web/governance.js`, `web/platform.js`, `web/structure.js`, `web/app.js` |
| **5. Рабочие экраны** | Сотрудник (устранение 4-кратного повтора шагов), Очередь (чистый заголовок, меню «⋯»), Инциденты (вкладки + панель создания), База знаний (вкладки + панель) | `web/index.html`, `web/app.js`, `web/dialogue.js`, `web/incidents.js`, `web/knowledge-lifecycle.js` |
| **6. Экраны ИИ** | Теневой режим (вкладки, единый блок допущений), Оценка качества ИИ (шаги), Проверка ответов | `web/index.html`, `web/shadow.js`, `web/evaluation.js`, `web/ai-quality.js` |
| **7. Прочие разделы** | Бизнес-процессы, Объекты и QR, Отчёты, 1С, Цифровой двойник | `web/index.html`, `web/operations.js`, `web/workflow-builder.js`, `web/one-c.js`, `web/digital-twin.js` |
| **8. Зачистка CSS (опц.)** | Консолидация дублирующих правил из цепочки CSS-файлов в `refresh.css` и профильные стили | `web/*.css` |

Каждый этап 3–7 проходит цикл: `@ux-writer.md` (сжатие текстов) → `@ui-refactor.md` (код, светлая/тёмная тема, адаптив) → `node --test tests/*.test.cjs`.
