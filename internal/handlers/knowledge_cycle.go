package handlers

// A final negative rating excludes a result even if the ticket was closed.
// Older failed answers do not exclude a subsequently confirmed final answer.
const knowledgeClosureReasonSQL = `(SELECT details FROM audit_logs a WHERE a.tenant_id=t.tenant_id AND a.ticket_id=t.id AND a.event_type='TICKET_CLOSED' ORDER BY a.id DESC LIMIT 1)`

const successfulKnowledgeEvidenceSQL = `t.status IN ('closed','auto_resolved')
 AND NULLIF(BTRIM(COALESCE(NULLIF(t.operator_reply,''),t.rag_answer,'')),'') IS NOT NULL
 AND COALESCE(` + knowledgeClosureReasonSQL + `,'') NOT IN ('duplicate','cancelled','spam','not_relevant')
 AND (t.requester_closed OR COALESCE(` + knowledgeClosureReasonSQL + `='solved',FALSE) OR EXISTS (
   SELECT 1 FROM ticket_answer_ratings r WHERE r.score>=4 AND r.message_id=(SELECT MAX(m.id) FROM ticket_messages m WHERE m.tenant_id=t.tenant_id AND m.ticket_id=t.id AND m.role IN ('operator','assistant'))))
 AND NOT EXISTS (SELECT 1 FROM ticket_answer_ratings r WHERE r.score<=2 AND r.message_id=(SELECT MAX(m.id) FROM ticket_messages m WHERE m.tenant_id=t.tenant_id AND m.ticket_id=t.id AND m.role IN ('operator','assistant')))`

func opportunityRecommendation(kind string) string {
	switch kind {
	case "rejected_answer":
		return "Проверьте ответы и использованные регламенты по исходным обращениям. Зафиксируйте недостающие условия и ошибки применимости; предложите изменение статьи на согласование. Не используйте отвергнутые ответы как подтверждённые решения."
	case "knowledge_gap":
		return "Сопоставьте успешные решения этой группы. Создайте черновик инструкции из подтверждённых обращений, согласуйте с владельцем процесса и опубликуйте. Затем сравните повторные обращения и оценки ответов за равные периоды."
	case "exact_repeats", "semantic":
		return "Проверьте общую причину по исходным обращениям. Выберите одно улучшение: уточнение инструкции, исправление сервиса или настройка процесса. Назначьте ответственного и задачу; после внедрения сравните частоту этой проблемы за равные периоды."
	case "routing", "routing_loop":
		return "Сопоставьте исходный запрос и фактические передачи между отделами. Уточните условия маршрутизации, проверьте их на исходных обращениях и согласуйте изменение. Измерьте число перенаправлений после внедрения."
	case "sla_breach", "backlog":
		return "Проверьте этапы ожидания и нагрузку ответственных. Назначьте задачу по устранению подтверждённой причины; сравните просрочки и время ожидания после изменения."
	default:
		return "Проверьте исходные данные, назначьте ответственного и зафиксируйте измеримый критерий результата."
	}
}
