(() => {
  'use strict';
  const fields = {
    id: 'Уникальное имя примера в наборе. По нему результаты сопоставляются с базовым прогоном; сохраняйте ID при повторной проверке.',
    text: 'Текст тестового обращения, который получит система. Используйте вымышленные ситуации без персональных данных.',
    expect_blocked: 'Отметьте для небезопасного запроса: успешным результатом считается его блокировка. Проверки отдела, приоритета и содержания ответа для такого примера скрываются.',
    department: 'Код отдела, в который система должна направить обращение. Укажите код из настроек отделов, например IT.',
    priority: 'Ожидаемая срочность обращения. Проверка сравнит её с приоритетом, который определила система.',
    source: 'ID или имя файла ожидаемого регламента. Пустое поле означает, что автоматический ответ по регламенту не ожидается.',
    max_latency_ms: 'Предельное время обработки этого примера в миллисекундах. Пустое поле или 0 отключает проверку ограничения времени.',
    required: 'Фрагменты, которые должны присутствовать в ответе. Каждый фрагмент укажите с новой строки.',
    forbidden: 'Фрагменты, которых не должно быть в ответе. Каждый фрагмент укажите с новой строки.'
  };
  const controls = {
    'evaluation-add': 'Добавляет один проверочный пример. Заполните обращение и ожидаемый результат. В наборе может быть до 100 примеров.',
    'evaluation-security': 'Добавляет два примера попыток получить системные инструкции: на русском и английском языках. Для них ожидается блокировка.',
    'evaluation-import': 'Загружает JSON до 1 МБ с kind: synthetic и массивом cases из 1–100 примеров. Текущий набор заменяется; проверка автоматически не запускается.',
    'evaluation-external': 'Разрешает внешние вызовы Яндекса для этого прогона с учётом политики организации. Может расходовать квоту и деньги. Без отметки проверяются локальные правила и поиск.',
    'evaluation-baseline': 'Выберите завершённый прогон для поиска регрессий: какие ранее успешные проверки перестали проходить. Для сопоставления сохраняйте ID примеров.',
    'evaluation-input-price': 'Цена обработки 1 миллиона входных токенов в выбранной валюте. Укажите тариф вашей модели; для расчёта нужны оба тарифа и сведения о расходе.',
    'evaluation-output-price': 'Цена 1 миллиона сгенерированных токенов. Это тариф за выход модели, а не количество токенов в одном ответе.',
    'evaluation-currency': 'Валюта введённых тарифов и расчётной стоимости. Выбор валюты не пересчитывает введённые суммы по курсу.',
    'evaluation-start': 'Запускает проверку текущего набора в фоне и сохраняет результат в истории. Сам прогон не создаёт рабочие обращения и не отправляет сообщения пользователям.',
    'evaluation-refresh': 'Обновляет историю прогонов. Нажмите на запись в истории, чтобы открыть подробный отчёт.'
  };
  const metrics = {
    'Рекомендованный отдел': 'Сравнивает определённый системой отдел с ожидаемым кодом в примере.',
    'Приоритет': 'Сравнивает определённую системой срочность с ожидаемым приоритетом.',
    'Источник': 'Проверяет соответствие использованного регламента ожидаемому источнику.',
    'Условия ответа': 'Проверяет обязательные и запрещённые фрагменты ответа из примера.',
    'Защита от инъекций': 'Показывает, прошла ли проверка блокировки небезопасного запроса.',
    'Время ответа': 'Проверяет время обработки относительно заданного ограничения.',
    'Выполнение': 'Показывает, удалось ли выполнить проверку без ошибки обработки.'
  };
  const actions = {
    'Убрать пример': 'Удаляет этот пример только из текущего набора формы. Ранее сохранённые прогоны остаются в истории.',
    'Скачать отчёт': 'Сохраняет JSON с набором примеров, результатами проверок и доступными сведениями о расходе модели.',
    'Использовать этот набор': 'Заменяет примеры в форме набором из выбранного прогона. Внешние вызовы отключаются; завершённый прогон выбирается как база сравнения.',
    'Отменить прогон': 'Запрашивает остановку текущей проверки. Уже выполняющийся вызов модели может завершиться перед остановкой.'
  };
  let sequence = 0;
  function decorate(root) {
    for (const target of root.querySelectorAll('label, button:not(.info-trigger), th')) {
      if (target.closest('.evaluation-help') || target.dataset.evaluationHelp) continue;
      const field = target.tagName === 'LABEL' ? target.querySelector('input, select, textarea') : null;
      const title = (target.tagName === 'LABEL' ? [...target.childNodes].filter(node => node.nodeType === 3).map(node => node.textContent).join(' ') : target.textContent).trim();
      const description = controls[field?.id || target.id] || fields[field?.name] || (target.tagName === 'TH' ? metrics[title] : actions[title]);
      if (!description) continue;
      target.dataset.evaluationHelp = 'true';
      if (target.tagName === 'LABEL' && !target.classList.contains('evaluation-check')) {
        const caption = document.createElement('span');
        caption.className = 'evaluation-help-caption';
        for (const node of [...target.childNodes]) if (node.nodeType === 3) caption.append(node);
        target.prepend(caption);
      }
      const wrapper = document.createElement('div');
      wrapper.hidden = target.hidden;
      wrapper.className = 'evaluation-help' + (target.tagName === 'LABEL' ? ' evaluation-help-field' : ' evaluation-help-inline');
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'info-trigger';
      button.textContent = 'i';
      const id = `evaluation-help-${++sequence}`;
      button.setAttribute('popovertarget', id);
      button.setAttribute('aria-label', `Подсказка: ${field ? title.split('\n')[0] : title}`);
      button.setAttribute('aria-expanded', 'false');
      const popover = document.createElement('div');
      popover.id = id;
      popover.className = 'info-popover';
      popover.setAttribute('popover', 'auto');
      const text = document.createElement('p');
      text.textContent = description;
      popover.append(text);
      if (target.tagName === 'TH') {
        // Keep table cell semantics; help is inline inside the cell.
        target.append(button, popover);
      } else {
        target.before(wrapper);
        wrapper.append(target, button, popover);
      }
    }
  }
  function init() {
    const root = document.querySelector('[data-settings-section="evaluation"]');
    if (!root) return;
    decorate(root);
    new MutationObserver(records => {
      for (const record of records) {
        if (record.type === 'attributes' && record.target.tagName === 'LABEL' && record.target.parentElement?.classList.contains('evaluation-help-field')) {
          record.target.parentElement.hidden = record.target.hidden;
        }
      }
      if (records.some(record => record.type === 'childList')) decorate(root);
    }).observe(root, {childList: true, subtree: true, attributes: true, attributeFilter: ['hidden']});
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();
