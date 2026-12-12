package channels

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

type telegramCommandFunc func(context.Context, string, any) error

func handleTelegramEmployee(ctx context.Context, update telegramUpdate, service EmployeeTickets, loader settings.Loader, ingest IngestFunc, command telegramCommandFunc, sessions ...*telegramDrafts) error {
	drafts := newTelegramDrafts()
	if len(sessions) > 0 && sessions[0] != nil {
		drafts = sessions[0]
	}
	chatID := update.Message.Chat.ID
	if update.Callback != nil {
		callback := update.Callback
		// Acknowledge promptly even if a stale/forwarded button cannot be used.
		if err := command(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": callback.ID}); err != nil {
			return err
		}
		if callback.Message.Chat.Type != "private" || callback.Message.Chat.ID <= 0 || callback.From.ID != callback.Message.Chat.ID {
			return nil
		}
		chatID = callback.Message.Chat.ID
		action := callback.Data
		if len(action) > 64 {
			action = "invalid"
		}
		if strings.HasPrefix(action, "emp:rate:") {
			parts := strings.Split(action, ":")
			if len(parts) != 5 {
				return nil
			}
			id, e1 := strconv.Atoi(parts[2])
			message, e2 := strconv.ParseInt(parts[3], 10, 64)
			score, e3 := strconv.Atoi(parts[4])
			dialogue, ok := service.(EmployeeDialogue)
			if !ok || e1 != nil || e2 != nil || e3 != nil {
				return nil
			}
			if err := dialogue.BotRate(ctx, fmt.Sprintf("tg:%d", chatID), id, message, score); err != nil {
				return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: "Не удалось оценить ответ. Откройте своё обращение заново.", Buttons: [][]telegramButton{menuButton()}}))
			}
			ticket, err := service.BotTicket(ctx, fmt.Sprintf("tg:%d", chatID), id)
			if err != nil {
				return err
			}
			screen := employeeTicketScreen(ticket, 0)
			screen.KeepHistory = true
			body := telegramScreenBody(chatID, screen)
			if callback.Message.MessageID > 0 {
				body["message_id"] = callback.Message.MessageID
				return command(ctx, "editMessageText", body)
			}
			return command(ctx, "sendMessage", body)
		}
		if strings.HasPrefix(action, "emp:read:") {
			id, err := strconv.Atoi(strings.TrimPrefix(action, "emp:read:"))
			if err != nil || id <= 0 || service == nil || callback.Message.MessageID <= 0 {
				return nil
			}
			ticket, err := service.BotTicket(ctx, fmt.Sprintf("tg:%d", chatID), id)
			if err != nil || ticket.OperatorReply == nil || strings.TrimSpace(*ticket.OperatorReply) == "" {
				return nil
			}
			return command(ctx, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": callback.Message.MessageID})
		}
		drafts.close(chatID)
		if action == "emp:new" {
			if dialogue, ok := service.(EmployeeDialogue); ok {
				if err := dialogue.BotActivate(ctx, fmt.Sprintf("tg:%d", chatID), 0); err != nil {
					return err
				}
			}
		}
		screen := employeeAction(ctx, fmt.Sprintf("tg:%d", chatID), action, service, loader)
		if _, ok := service.(EmployeeDialogue); ok && (strings.HasPrefix(action, "emp:ticket:") || strings.HasPrefix(action, "emp:yes:") || strings.HasPrefix(action, "emp:no:") || strings.HasPrefix(action, "emp:rating")) {
			screen.KeepHistory = true
		}
		body := telegramScreenBody(chatID, screen)
		if callback.Message.MessageID > 0 {
			body["message_id"] = callback.Message.MessageID
			err := command(ctx, "editMessageText", body)
			if err == nil && action == "emp:new" {
				drafts.open(chatID)
			} else if err == nil && action == "emp:find" {
				drafts.openLookup(chatID)
			}
			return err
		}
		err := command(ctx, "sendMessage", body)
		if err == nil && action == "emp:new" {
			drafts.open(chatID)
		} else if err == nil && action == "emp:find" {
			drafts.openLookup(chatID)
		}
		return err
	}
	if update.Message.Chat.Type != "private" || chatID <= 0 || update.Message.From.ID != chatID {
		return nil
	}
	text := strings.TrimSpace(update.Message.Text)
	if text == "" {
		return nil
	}
	sender := fmt.Sprintf("tg:%d", chatID)
	if reply, linked, handled := botLinkCommandResult(ctx, sender, text, service); handled {
		drafts.close(chatID)
		drafts.clearOTP(chatID)
		screen := telegramScreen{Text: reply, Buttons: [][]telegramButton{menuButton()}}
		if linked {
			screen = telegramScreen{
				Text:    reply + "\n\n**Поддержка сотрудников**\nВыберите действие ниже. Для отправки заявки нажмите «Новое обращение».",
				Buttons: employeeMainMenu(ctx, loader).Buttons,
			}
		}
		err := command(ctx, "sendMessage", telegramScreenBody(chatID, screen))
		if err == nil && update.Message.MessageID > 0 {
			_ = command(ctx, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": update.Message.MessageID})
		}
		return err
	}
	if accessSvc, ok := service.(BotRequesterAccess); ok {
		accessStatus, accessErr := accessSvc.BotAccessCheck(ctx, sender)
		if accessErr == nil {
			if accessStatus.Suspended {
				drafts.close(chatID)
				return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: security.WorkspaceSuspendedReply}))
			}
			// Handle QR deep link (/start asset_<id>).
			if assetID, isAsset := parseAssetDeepLink(text); isAsset {
				asset, assetErr := accessSvc.BotAssetInfo(ctx, assetID)
				if assetErr != nil {
					drafts.close(chatID)
					return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: "Объект по QR-коду не найден или отключён.", Buttons: [][]telegramButton{menuButton()}}))
				}
				if dialogue, ok := service.(EmployeeDialogue); ok {
					_ = dialogue.BotActivate(ctx, sender, 0)
				}
				drafts.close(chatID)
				drafts.setAsset(chatID, asset.ID)
				if accessStatus.Mode == settings.RequesterAccessEmailDomainOTP && !accessStatus.Verified {
					domainsText := strings.Join(accessStatus.AllowedDomains, ", ")
					prompt := fmt.Sprintf("Объект: **%s**\n\nДля подачи обращения подтвердите корпоративную почту (домены: %s). Отправьте ваш email в ответном сообщении.", shortTelegramText(asset.Name, 160), domainsText)
					return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: prompt, Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
				}
				drafts.open(chatID)
				return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: formatAssetPrompt(asset), Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
			}
			// Handle email_domain_otp verification step for unverified requesters.
			if accessStatus.Mode == settings.RequesterAccessEmailDomainOTP && !accessStatus.Verified && !strings.HasPrefix(text, "/") {
				if pendingEmail, waitingCode := drafts.pendingOTP(chatID); waitingCode && isSixDigitCode(text) {
					verifiedEmail, vErr := accessSvc.BotVerifyOTP(ctx, sender, pendingEmail, text)
					if vErr != nil {
						return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: botOTPVerifyErrorMessage(vErr), Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
					}
					drafts.clearOTP(chatID)
					if pendingAssetID := drafts.asset(chatID); pendingAssetID != "" {
						if asset, aErr := accessSvc.BotAssetInfo(ctx, pendingAssetID); aErr == nil {
							drafts.open(chatID)
							return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: fmt.Sprintf("Корпоративная почта %s подтверждена!\n\n%s", verifiedEmail, formatAssetPrompt(asset)), Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
						}
					}
					drafts.open(chatID)
					return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: fmt.Sprintf("Корпоративная почта %s подтверждена! Теперь опишите вашу проблему одним сообщением.", verifiedEmail), Buttons: employeeMainMenu(ctx, loader).Buttons}))
				}
				if email, _, validEmail := security.NormalizeEmail(text); validEmail {
					if rErr := accessSvc.BotRequestOTP(ctx, sender, email); rErr != nil {
						return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: botOTPRequestErrorMessage(rErr, accessStatus.AllowedDomains), Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
					}
					drafts.openOTP(chatID, email)
					return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: fmt.Sprintf("Мы отправили 6-значный код подтверждения на %s. Введите его в ответном сообщении (код действует 10 минут).", email), Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
				}
				domainsText := strings.Join(accessStatus.AllowedDomains, ", ")
				return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: fmt.Sprintf("Для подачи обращения подтвердите корпоративную почту (разрешённые домены: %s). Отправьте ваш email в ответном сообщении.", domainsText), Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
			}
		}
	}
	if strings.HasPrefix(text, "/") && !(text == "/skip" && drafts.intake.get(chatID) != nil) {
		drafts.close(chatID)
		drafts.clearOTP(chatID)
		fields := strings.Fields(text)
		name, _, _ := strings.Cut(fields[0], "@")
		screen := employeeMainMenu(ctx, loader)
		switch name {
		case "/start", "/menu", "/cancel":
		case "/new":
			if dialogue, ok := service.(EmployeeDialogue); ok {
				if err := dialogue.BotActivate(ctx, sender, 0); err != nil {
					return err
				}
			}
			screen = employeeAction(ctx, sender, "emp:new", service, loader)
		case "/help":
			screen = employeeAction(ctx, sender, "emp:help", service, loader)
		case "/ticket":
			if len(fields) != 2 {
				screen = employeeAction(ctx, sender, "emp:find", service, loader)
			} else if id, err := strconv.Atoi(strings.TrimPrefix(fields[1], "#")); err == nil && id > 0 {
				screen = employeeAction(ctx, sender, fmt.Sprintf("emp:ticket:%d", id), service, loader)
			} else {
				screen = employeeAction(ctx, sender, "emp:find", service, loader)
			}
		default:
			screen.Text = "Такой команды нет. Выберите действие в меню сотрудника."
		}
		err := command(ctx, "sendMessage", telegramScreenBody(chatID, screen))
		if err == nil && name == "/new" {
			drafts.open(chatID)
		} else if err == nil && (name == "/ticket" && len(fields) != 2) {
			drafts.openLookup(chatID)
		}
		return err
	}
	if drafts.waitingLookup(chatID) {
		if id, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(text), "#")); err == nil && id > 0 {
			drafts.close(chatID)
			screen := employeeAction(ctx, sender, fmt.Sprintf("emp:ticket:%d", id), service, loader)
			screen.KeepHistory = true
			return command(ctx, "sendMessage", telegramScreenBody(chatID, screen))
		}
		drafts.close(chatID)
	}
	if !drafts.waiting(chatID) {
		if dialogue, ok := service.(EmployeeDialogue); ok {
			key := fmt.Sprintf("tg-message:%d", update.Message.MessageID)
			ticket, err := dialogue.BotContinue(ctx, sender, text, key)
			if err == nil {
				return command(ctx, "sendMessage", telegramScreenBody(chatID, employeeDialogueUpdate(ticket)))
			}
			if !errors.Is(err, ErrNoActiveDialogue) {
				return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: "Не удалось добавить сообщение. Проверьте, что обращение открыто, и повторите отправку.", Buttons: [][]telegramButton{menuButton()}, KeepHistory: true}))
			}
		}
	}
	seamlessDirect := false
	if !drafts.waiting(chatID) {
		if accessSvc, ok := service.(BotRequesterAccess); ok {
			if st, err := accessSvc.BotAccessCheck(ctx, sender); err == nil && (st.Mode == settings.RequesterAccessOpenChannels || (st.Mode == settings.RequesterAccessEmailDomainOTP && st.Verified)) {
				seamlessDirect = true
				drafts.open(chatID)
			}
		}
	}
	if !drafts.waiting(chatID) && !seamlessDirect {
		return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{
			Text:    "Чтобы отправить обращение, нажмите «✍️ Новое обращение», затем опишите проблему одним сообщением.",
			Buttons: [][]telegramButton{{{"✍️ Новое обращение", "emp:new"}}, menuButton()},
		}))
	}
	_ = command(ctx, "sendChatAction", map[string]any{"chat_id": chatID, "action": "typing"})
	key := ""
	if update.Message.MessageID > 0 {
		key = fmt.Sprintf("tg-message:%d", update.Message.MessageID)
	}
	attachedAssetID := drafts.asset(chatID)
	var draft *intakeDraft
	if attachedAssetID == "" {
		var question string
		draft, question = drafts.intake.advance(chatID, text, key)
		if question != "" {
			return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: question, Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
		}
	}
	request := models.IngestRequest{Channel: "bot", Sender: sender, AssetID: attachedAssetID, Message: text, RequireConfirmation: true, IdempotencyKey: key}
	request.BotMessageKeys = intakeMessageKeys(draft, key)
	if draft != nil {
		request.Message = draft.Message
		request.Intake = &draft.Details
		request.IdempotencyKey = draft.Key
	}
	result, err := ingest(ctx, request)
	if err != nil {
		return command(ctx, "sendMessage", telegramScreenBody(chatID, telegramScreen{Text: botIngestErrorMessage(err), Buttons: [][]telegramButton{{{"↩️ Отмена", "emp:menu"}}}}))
	}
	drafts.close(chatID)
	if dialogue, ok := service.(EmployeeDialogue); ok {
		if err := dialogue.BotActivate(ctx, fmt.Sprintf("tg:%d", chatID), result.TicketID); err != nil {
			return err
		}
		ticket, err := service.BotTicket(ctx, fmt.Sprintf("tg:%d", chatID), result.TicketID)
		if err != nil {
			return err
		}
		screen := employeeTicketScreen(ticket, 0)
		screen.KeepHistory = true
		return command(ctx, "sendMessage", telegramScreenBody(chatID, screen))
	}
	text = fmt.Sprintf("**Обращение #%d принято**\nОтдел: %s\nПриоритет: %s\nСтатус: %s\n\n", result.TicketID, shortTelegramText(botDepartment(result.Department), 120), botPriority(result.Priority), botStatus(result.Status)) + intakeReceipt(draft) + result.ReplyText
	if result.AutoReplied {
		text = strings.TrimSuffix(text, "\n\nЕсли решение не помогло, просто напишите сюда ещё раз — мы подключим специалиста.")
	} else {
		text += "\n\nОтвет специалиста придёт в этот чат. Повторно отправлять обращение не нужно."
	}
	screen := employeeReplyScreen(result.TicketID, text)
	if result.AutoReplied && result.Status == "awaiting_confirmation" {
		screen.Buttons = append([][]telegramButton{{{"Вопрос решён", fmt.Sprintf("emp:yes:%d", result.TicketID)}}, {{"Не помогло", fmt.Sprintf("emp:no:%d", result.TicketID)}}}, screen.Buttons...)
	}
	err = command(ctx, "sendMessage", telegramScreenBody(chatID, screen))
	// Remove the submitted text only after the ticket and its result were saved.
	// A cleanup failure must never invite a duplicate submission.
	if err == nil && update.Message.MessageID > 0 {
		_ = command(ctx, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": update.Message.MessageID})
	}
	return err
}

func employeeDialogueUpdate(ticket models.Ticket) telegramScreen {
	screen := employeeTicketScreen(ticket, 0)
	screen.KeepHistory = true
	screen.Text = fmt.Sprintf("Обращение #%d · %s\nСообщение сохранено. Ответ специалиста появится здесь и на сайте.", ticket.ID, botStatus(ticket.Status))
	if len(ticket.Messages) > 0 {
		last := ticket.Messages[len(ticket.Messages)-1]
		if last.Role == "assistant" {
			screen.Text = fmt.Sprintf("Обращение #%d\n\n%s", ticket.ID, stripKnowledgeSource(last.Body))
		}
	}
	return screen
}
