package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"flowops-ai/internal/intake"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

type maxUpdate struct {
	Callback *struct {
		ID      string `json:"callback_id"`
		Payload string `json:"payload"`
		User    struct {
			UserID int64 `json:"user_id"`
		} `json:"user"`
	} `json:"callback"`
	UpdateType string `json:"update_type"`
	Marker     int64  `json:"marker"`
	Payload    string `json:"payload"`
	User       struct {
		UserID int64 `json:"user_id"`
	} `json:"user"`
	ChatID  int64 `json:"chat_id"`
	Message struct {
		Body struct {
			Text string `json:"text"`
			MID  string `json:"mid"`
		} `json:"body"`
		Sender struct {
			UserID int64 `json:"user_id"`
			IsBot  bool  `json:"is_bot"`
		} `json:"sender"`
		Recipient struct {
			ChatID   int64  `json:"chat_id"`
			ChatType string `json:"chat_type"`
		} `json:"recipient"`
	} `json:"message"`
}

func maxRequest(ctx context.Context, cfg Config, method, endpoint string, query url.Values, body any) (*http.Response, error) {
	target := cfg.maxURL() + endpoint
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("MAX endpoint must use HTTPS")
	}
	if len(query) != 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", cfg.MaxToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return cfg.maxHTTPClient().Do(req)
}

func sendMaxMessage(ctx context.Context, cfg Config, targetType, targetID, text string) error {
	query := url.Values{targetType: {targetID}}
	resp, err := maxRequest(ctx, cfg, http.MethodPost, "/messages", query, map[string]string{"text": FormatMAXMarkdown(text)})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("MAX send message returned %s", resp.Status)
	}
	return nil
}

func sendMaxScreen(ctx context.Context, cfg Config, userID int64, screen telegramScreen) error {
	return sendMaxScreenToTarget(ctx, cfg, "user_id", strconv.FormatInt(userID, 10), screen)
}

func sendMaxScreenToTarget(ctx context.Context, cfg Config, targetType, targetID string, screen telegramScreen) error {
	buttons := [][]map[string]string{}
	for _, row := range screen.Buttons {
		converted := []map[string]string{}
		for _, b := range row {
			converted = append(converted, map[string]string{"type": "callback", "text": b.Text, "payload": b.Data})
		}
		if len(converted) > 0 {
			buttons = append(buttons, converted)
		}
	}
	text := telegramTextPages(screen.Text, 3500)[0]
	body := map[string]any{"text": FormatMAXMarkdown(text)}
	if len(buttons) > 0 {
		body["attachments"] = []any{map[string]any{"type": "inline_keyboard", "payload": map[string]any{"buttons": buttons}}}
	}
	resp, err := maxRequest(ctx, cfg, http.MethodPost, "/messages", url.Values{targetType: {targetID}}, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("MAX screen returned %s", resp.Status)
	}
	return nil
}

func handleMaxCallback(ctx context.Context, cfg Config, update maxUpdate, service EmployeeTickets) error {
	if update.Callback == nil || update.Callback.User.UserID <= 0 || strings.EqualFold(update.Message.Recipient.ChatType, "chat") || strings.EqualFold(update.Message.Recipient.ChatType, "channel") {
		return nil
	}
	callback := update.Callback
	user := callback.User.UserID
	sender := fmt.Sprintf("max:%d", user)
	resp, err := maxRequest(ctx, cfg, http.MethodPost, "/answers", url.Values{"callback_id": {callback.ID}}, map[string]string{"notification": "Принято"})
	if err == nil {
		resp.Body.Close()
	}
	action := callback.Payload
	if len(action) > 128 {
		return nil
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
		if err = dialogue.BotRate(ctx, sender, id, message, score); err != nil {
			return sendMaxMessage(ctx, cfg, "user_id", strconv.FormatInt(user, 10), "Не удалось оценить ответ. Откройте своё обращение заново.")
		}
		action = fmt.Sprintf("emp:ticket:%d", id)
	}
	if action == "emp:new" {
		if dialogue, ok := service.(EmployeeDialogue); ok {
			if err = dialogue.BotActivate(ctx, sender, 0); err != nil {
				return err
			}
		}
	}
	return sendMaxScreen(ctx, cfg, user, employeeAction(ctx, sender, action, service, cfg.BuilderConfig))
}

func fetchMaxBotInfo(ctx context.Context, cfg Config) (int64, string, string, error) {
	resp, err := maxRequest(ctx, cfg, http.MethodGet, "/me", nil, nil)
	if err != nil {
		return 0, "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, "", "", fmt.Errorf("MAX /me returned %s", resp.Status)
	}
	var payload struct {
		UserID    int64  `json:"user_id"`
		ID        int64  `json:"id"`
		Username  string `json:"username"`
		Name      string `json:"name"`
		FirstName string `json:"first_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&payload); err != nil {
		return 0, "", "", err
	}
	id := payload.UserID
	if id == 0 {
		id = payload.ID
	}
	name := strings.TrimSpace(payload.Name)
	if name == "" {
		name = strings.TrimSpace(payload.FirstName)
	}
	return id, strings.TrimSpace(payload.Username), name, nil
}

func runMax(ctx context.Context, cfg Config, ingest IngestFunc, logger interface {
	Info(string, ...any)
	Error(string, ...any)
}, services ...EmployeeTickets) {
	ctx = security.WithTenantID(ctx, cfg.TenantID)
	cfg.updateStatus("max", "starting", "")
	if cfg.MetadataUpdate != nil {
		setupCtx, setupCancel := context.WithTimeout(ctx, 10*time.Second)
		if botID, username, name, infoErr := fetchMaxBotInfo(setupCtx, cfg); infoErr == nil {
			meta := map[string]string{"status": "connected", "last_error": ""}
			if botID > 0 {
				meta["bot_id"] = strconv.FormatInt(botID, 10)
			}
			if username != "" {
				meta["bot_username"] = username
			}
			if name != "" {
				meta["bot_name"] = name
			}
			cfg.updateMetadata("max", meta)
			if logger != nil && (username != "" || name != "") {
				logger.Info("MAX bot identified", "tenant_id", cfg.TenantID, "bot_username", username)
			}
		} else if logger != nil {
			logger.Error("MAX /me lookup failed", "error", "operation failed")
		}
		setupCancel()
	}
	var employeeTickets EmployeeTickets
	if len(services) > 0 {
		employeeTickets = services[0]
	}
	drafts := newIntakeDrafts()
	if planner, ok := employeeTickets.(interface {
		BotIntakePlan(context.Context, string, string, intake.Details) intake.Plan
	}); ok {
		drafts.planFn = func(chat int64, message string, details intake.Details) intake.Plan {
			return planner.BotIntakePlan(ctx, fmt.Sprintf("max:%d", chat), message, details)
		}
	}
	receipts := newMessageReceipts()
	lookups := make(map[int64]time.Time)
	assets := make(map[int64]string)
	otpPendingMap := make(map[int64]otpPending)
	var marker int64
	for ctx.Err() == nil {
		drafts.purgeExpired()
		query := url.Values{"timeout": {"30"}, "types": {"message_created,bot_started,message_callback"}}
		if marker > 0 {
			query.Set("marker", strconv.FormatInt(marker, 10))
		}
		resp, err := maxRequest(ctx, cfg, http.MethodGet, "/updates", query, nil)
		if err == nil {
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				err = fmt.Errorf("MAX polling returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
			} else {
				var updates []maxUpdate
				var payload struct {
					Updates []maxUpdate `json:"updates"`
					Marker  int64       `json:"marker"`
				}
				err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload)
				resp.Body.Close()
				updates = payload.Updates
				if err == nil {
					if payload.Marker > marker {
						marker = payload.Marker
					}
					for _, update := range updates {
						if update.Marker > marker {
							marker = update.Marker
						}
						if update.UpdateType == "message_callback" {
							var service EmployeeTickets
							if len(services) > 0 {
								service = services[0]
							}
							if update.Callback != nil {
								drafts.close(update.Callback.User.UserID)
								delete(lookups, update.Callback.User.UserID)
								delete(assets, update.Callback.User.UserID)
								delete(otpPendingMap, update.Callback.User.UserID)
							}
							if err := handleMaxCallback(ctx, cfg, update, service); err != nil {
								logger.Error("MAX callback failed", "error", "operation failed")
							} else if update.Callback != nil && update.Callback.Payload == "emp:find" && update.Callback.User.UserID > 0 {
								lookups[update.Callback.User.UserID] = time.Now().Add(10 * time.Minute)
							}
							continue
						}
						if update.UpdateType == "bot_started" {
							userID := update.User.UserID
							if userID == 0 {
								userID = update.Message.Sender.UserID
							}
							drafts.close(userID)
							delete(lookups, userID)
							delete(assets, userID)
							delete(otpPendingMap, userID)
							chatID := update.ChatID
							if chatID == 0 {
								chatID = update.Message.Recipient.ChatID
							}
							target, targetID := "user_id", userID
							if targetID == 0 {
								target, targetID = "chat_id", chatID
							}
							if targetID != 0 {
								var service EmployeeTickets
								if len(services) > 0 {
									service = services[0]
								}
								payload := strings.TrimSpace(update.Payload)
								screen := employeeMainMenu(ctx, cfg.BuilderConfig)
								if userID != 0 && strings.HasPrefix(payload, "link_") {
									if reply, linked, handled := botLinkCommandResult(ctx, fmt.Sprintf("max:%d", userID), "/link "+payload, service); handled {
										if linked {
											screen = telegramScreen{
												Text:    reply + "\n\n**Поддержка сотрудников**\nВыберите действие ниже. Для отправки заявки нажмите «Новое обращение».",
												Buttons: screen.Buttons,
											}
										} else {
											screen = telegramScreen{Text: reply, Buttons: [][]telegramButton{menuButton()}}
										}
									}
								} else if userID != 0 && strings.HasPrefix(payload, "asset_") {
									if accessSvc, ok := service.(BotRequesterAccess); ok {
										senderKey := fmt.Sprintf("max:%d", userID)
										if st, err := accessSvc.BotAccessCheck(ctx, senderKey); err == nil {
											if st.Suspended {
												screen = telegramScreen{Text: security.WorkspaceSuspendedReply}
											} else if assetID, okAsset := parseAssetDeepLink(payload); okAsset {
												if asset, aErr := accessSvc.BotAssetInfo(ctx, assetID); aErr == nil {
													if dialogue, ok := service.(EmployeeDialogue); ok {
														_ = dialogue.BotActivate(ctx, senderKey, 0)
													}
													assets[userID] = asset.ID
													if st.Mode == settings.RequesterAccessEmailDomainOTP && !st.Verified {
														screen = telegramScreen{Text: fmt.Sprintf("Объект: **%s**\n\nДля подачи обращения подтвердите корпоративную почту (домены: %s). Отправьте ваш email в ответном сообщении.", shortTelegramText(asset.Name, 160), strings.Join(st.AllowedDomains, ", "))}
													} else {
														screen = telegramScreen{Text: formatAssetPrompt(asset)}
													}
												} else {
													screen = telegramScreen{Text: "Объект по QR-коду не найден или отключён.", Buttons: [][]telegramButton{menuButton()}}
												}
											}
										}
									}
								}
								if sendErr := sendMaxScreenToTarget(ctx, cfg, target, strconv.FormatInt(targetID, 10), screen); sendErr != nil {
									logger.Error("MAX welcome failed", "error", "operation failed")
								}
							}
							continue
						}
						if update.UpdateType != "message_created" || update.Message.Sender.IsBot {
							continue
						}
						text := strings.TrimSpace(update.Message.Body.Text)
						if text == "" {
							continue
						}
						userID := update.Message.Sender.UserID
						chatID := update.Message.Recipient.ChatID
						if chatID == 0 {
							chatID = update.ChatID
						}
						sender, targetType, targetID := "", "", int64(0)
						isGroup := strings.EqualFold(update.Message.Recipient.ChatType, "chat") || strings.EqualFold(update.Message.Recipient.ChatType, "channel")
						if isGroup && chatID != 0 {
							sender, targetType, targetID = fmt.Sprintf("max_chat:%d", chatID), "chat_id", chatID
						} else if userID != 0 {
							sender, targetType, targetID = fmt.Sprintf("max:%d", userID), "user_id", userID
						} else if chatID != 0 {
							sender, targetType, targetID = fmt.Sprintf("max_chat:%d", chatID), "chat_id", chatID
						}
						privateUser := maxHasPrivateUser(update) && targetType == "user_id"
						if sender == "" {
							continue
						}
						receiptKey := ""
						if update.Message.Body.MID != "" {
							receiptKey = sender + "\x00" + update.Message.Body.MID
						}
						if !receipts.accept(receiptKey) {
							continue
						}
						var service EmployeeTickets
						if len(services) > 0 {
							service = services[0]
						}
						if reply, linked, handled := botLinkCommandResult(ctx, sender, text, service); handled {
							if privateUser {
								drafts.close(userID)
								delete(lookups, userID)
							}
							screen := telegramScreen{Text: reply, Buttons: [][]telegramButton{menuButton()}}
							if linked {
								screen = telegramScreen{
									Text:    reply + "\n\n**Поддержка сотрудников**\nВыберите действие ниже. Для отправки заявки нажмите «Новое обращение».",
									Buttons: employeeMainMenu(ctx, cfg.BuilderConfig).Buttons,
								}
							}
							if err := sendMaxScreenToTarget(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), screen); err != nil {
								logger.Error("MAX account link response failed", "error", "operation failed")
							}
							continue
						}
						if privateUser {
							if accessSvc, ok := service.(BotRequesterAccess); ok {
								if st, err := accessSvc.BotAccessCheck(ctx, sender); err == nil {
									if st.Suspended {
										drafts.close(userID)
										delete(assets, userID)
										delete(otpPendingMap, userID)
										_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), security.WorkspaceSuspendedReply)
										continue
									}
									if assetID, okAsset := parseAssetDeepLink(text); okAsset {
										drafts.close(userID)
										delete(lookups, userID)
										if asset, aErr := accessSvc.BotAssetInfo(ctx, assetID); aErr == nil {
											if dialogue, ok := service.(EmployeeDialogue); ok {
												_ = dialogue.BotActivate(ctx, sender, 0)
											}
											assets[userID] = asset.ID
											if st.Mode == settings.RequesterAccessEmailDomainOTP && !st.Verified {
												_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), fmt.Sprintf("Объект: %s\n\nДля подачи обращения подтвердите корпоративную почту (домены: %s). Отправьте ваш email в ответном сообщении.", shortTelegramText(asset.Name, 160), strings.Join(st.AllowedDomains, ", ")))
											} else {
												_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), formatAssetPrompt(asset))
											}
										} else {
											_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), "Объект по QR-коду не найден или отключён.")
										}
										continue
									}
									if st.Mode == settings.RequesterAccessEmailDomainOTP && !st.Verified && !strings.HasPrefix(text, "/") {
										if entry, okPending := otpPendingMap[userID]; okPending && time.Now().Before(entry.expires) && isSixDigitCode(text) {
											verifiedEmail, vErr := accessSvc.BotVerifyOTP(ctx, sender, entry.email, text)
											if vErr != nil {
												_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), botOTPVerifyErrorMessage(vErr))
												continue
											}
											delete(otpPendingMap, userID)
											if pendingAssetID := assets[userID]; pendingAssetID != "" {
												if asset, aErr := accessSvc.BotAssetInfo(ctx, pendingAssetID); aErr == nil {
													_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), fmt.Sprintf("Корпоративная почта %s подтверждена!\n\n%s", verifiedEmail, formatAssetPrompt(asset)))
													continue
												}
											}
											_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), fmt.Sprintf("Корпоративная почта %s подтверждена! Опишите вашу проблему одним сообщением.", verifiedEmail))
											continue
										}
										if email, _, validEmail := security.NormalizeEmail(text); validEmail {
											if rErr := accessSvc.BotRequestOTP(ctx, sender, email); rErr != nil {
												_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), botOTPRequestErrorMessage(rErr, st.AllowedDomains))
												continue
											}
											otpPendingMap[userID] = otpPending{email: email, expires: time.Now().Add(15 * time.Minute)}
											_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), fmt.Sprintf("Мы отправили 6-значный код подтверждения на %s. Введите его в ответном сообщении (код действует 10 минут).", email))
											continue
										}
										_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), fmt.Sprintf("Для подачи обращения подтвердите корпоративную почту (разрешённые домены: %s). Отправьте ваш email в ответном сообщении.", strings.Join(st.AllowedDomains, ", ")))
										continue
									}
								}
							}
						}
						if text == "/start" || strings.HasPrefix(text, "/start@") || strings.HasPrefix(text, "/start ") {
							if privateUser {
								drafts.close(userID)
								delete(lookups, userID)
								delete(assets, userID)
								delete(otpPendingMap, userID)
							}
							if sendErr := sendMaxScreenToTarget(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), employeeMainMenu(ctx, cfg.BuilderConfig)); sendErr != nil {
								logger.Error("MAX welcome failed", "error", "operation failed")
							}
							continue
						}
						if privateUser {
							if text == "/new" {
								delete(lookups, userID)
								if dialogue, ok := service.(EmployeeDialogue); ok {
									_ = dialogue.BotActivate(ctx, sender, 0)
								}
								drafts.close(userID)
								_ = sendMaxScreen(ctx, cfg, userID, employeeAction(ctx, sender, "emp:new", service, cfg.BuilderConfig))
								continue
							}
							if text == "/menu" || text == "/help" || text == "/ticket" || strings.HasPrefix(text, "/ticket ") {
								delete(lookups, userID)
								switch {
								case text == "/menu":
									_ = sendMaxScreen(ctx, cfg, userID, employeeMainMenu(ctx, cfg.BuilderConfig))
								case text == "/help":
									_ = sendMaxScreen(ctx, cfg, userID, employeeAction(ctx, sender, "emp:help", service, cfg.BuilderConfig))
								default:
									rawID := strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(text, "/ticket")), "#")
									if id, err := strconv.Atoi(rawID); err == nil && id > 0 {
										_ = sendMaxScreen(ctx, cfg, userID, employeeAction(ctx, sender, fmt.Sprintf("emp:ticket:%d", id), service, cfg.BuilderConfig))
									} else {
										if err := sendMaxScreen(ctx, cfg, userID, employeeAction(ctx, sender, "emp:find", service, cfg.BuilderConfig)); err == nil {
											lookups[userID] = time.Now().Add(10 * time.Minute)
										}
									}
								}
								continue
							}
							if until, ok := lookups[userID]; ok {
								delete(lookups, userID)
								if time.Now().Before(until) {
									if id, err := strconv.Atoi(strings.TrimPrefix(text, "#")); err == nil && id > 0 {
										_ = sendMaxScreen(ctx, cfg, userID, employeeAction(ctx, sender, fmt.Sprintf("emp:ticket:%d", id), service, cfg.BuilderConfig))
										continue
									}
								}
							}
							if drafts.expired(userID) {
								drafts.close(userID)
								_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), "Время уточнения истекло. Опишите проблему заново.")
								continue
							}
							if text == "/cancel" {
								drafts.close(userID)
								_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), "Обращение отменено. Опишите новую проблему, когда понадобится помощь.")
								continue
							}
							if id, resolved, handled := maxFeedbackCommand(text); handled {
								if dialogue, ok := service.(EmployeeDialogue); ok {
									ticket, err := dialogue.BotDecide(ctx, sender, id, resolved)
									if err == nil {
										_ = sendMaxScreen(ctx, cfg, userID, employeeTicketScreen(ticket, 0))
									} else {
										_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), "Не удалось изменить обращение. Проверьте номер и состояние.")
									}
									continue
								}
								reply := "Не удалось обновить обращение. Проверьте номер: доступны только ваши обращения."
								if service != nil {
									if _, err := service.BotFeedback(ctx, sender, id, resolved); err == nil {
										if resolved {
											reply = "Спасибо! Решение подтверждено."
										} else {
											reply = "Обращение передано специалисту. Ответ придёт в этот чат."
										}
									}
								}
								_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), reply)
								continue
							}
							if strings.HasPrefix(text, "/") && !(text == "/skip" && drafts.get(userID) != nil) {
								_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), "Опишите проблему сообщением. /cancel — отмена; /skip — пропустить уточнения; /yes НОМЕР и /no НОМЕР — оценить предложенное решение.")
								continue
							}
						}
						attachedAssetID := ""
						if privateUser {
							attachedAssetID = assets[userID]
						}
						request := models.IngestRequest{Channel: "bot", Sender: sender, AssetID: attachedAssetID, Message: text, RequireConfirmation: true}
						if update.Message.Body.MID != "" {
							request.IdempotencyKey = "max-message:" + update.Message.Body.MID
						}
						if privateUser && drafts.get(userID) == nil && attachedAssetID == "" {
							if dialogue, ok := service.(EmployeeDialogue); ok {
								ticket, err := dialogue.BotContinue(ctx, sender, text, request.IdempotencyKey)
								if err == nil {
									_ = sendMaxScreen(ctx, cfg, userID, employeeDialogueUpdate(ticket))
									continue
								}
								if !errors.Is(err, ErrNoActiveDialogue) {
									receipts.forget(receiptKey)
									_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), "Не удалось добавить сообщение. Проверьте, что обращение открыто, и повторите отправку.")
									continue
								}
							}
						}
						var draft *intakeDraft
						if privateUser && attachedAssetID == "" {
							var question string
							draft, question = drafts.advance(userID, text, request.IdempotencyKey)
							if question != "" {
								if err := sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), question); err != nil {
									receipts.forget(receiptKey)
									logger.Error("MAX clarification response failed", "error", "operation failed")
								}
								continue
							}
							if draft != nil {
								request.Message = draft.Message
								request.Intake = &draft.Details
								request.IdempotencyKey = draft.Key
							}
						}
						// Every consumed clarification ID belongs to the same creation.
						request.BotMessageKeys = intakeMessageKeys(draft, request.IdempotencyKey)
						result, ingestErr := ingest(ctx, request)
						if ingestErr != nil {
							receipts.forget(receiptKey)
							logger.Error("MAX ingest failed", "error", "operation failed")
							_ = sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), botIngestErrorMessage(ingestErr))
							continue
						}
						if privateUser {
							drafts.close(userID)
							delete(assets, userID)
						}
						if privateUser {
							if dialogue, ok := service.(EmployeeDialogue); ok {
								if err := dialogue.BotActivate(ctx, sender, result.TicketID); err == nil {
									if ticket, err := service.BotTicket(ctx, sender, result.TicketID); err == nil {
										_ = sendMaxScreen(ctx, cfg, userID, employeeTicketScreen(ticket, 0))
										continue
									}
								}
							}
						}
						reply := intakeReceipt(draft) + result.ReplyText
						if privateUser && result.AutoReplied && result.Status == "awaiting_confirmation" {
							reply += fmt.Sprintf("\n\nВопрос решён: /yes %d\nНе помогло: /no %d", result.TicketID, result.TicketID)
						}
						if sendErr := sendMaxMessage(ctx, cfg, targetType, strconv.FormatInt(targetID, 10), reply); sendErr != nil {
							LogOutgoing(logger, "bot", sender, result.TicketID, "AI", sendErr)
						} else {
							LogOutgoing(logger, "bot", sender, result.TicketID, "AI", nil)
						}
					}
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			cfg.updateStatus("max", "error", localizeMaxPollingError(err))
			logger.Error("MAX polling failed", "error", "operation failed")
			waitContext(ctx, 3*time.Second)
		} else if err == nil {
			cfg.updateStatus("max", "connected", "")
		}
	}
}

func localizeMaxPollingError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "401") || strings.Contains(msg, "403"):
		return "Токен бота MAX отклонён сервером"
	case isTimeoutError(err):
		return "Превышено время ожидания ответа от сервера MAX"
	default:
		return "Нет связи с сервером MAX"
	}
}

// A missing sender identity must not collapse unrelated chat drafts into key 0.
// Group messages must not alter the same user's private conversation either.
func maxHasPrivateUser(update maxUpdate) bool {
	kind := update.Message.Recipient.ChatType
	return update.Message.Sender.UserID > 0 && !strings.EqualFold(kind, "chat") && !strings.EqualFold(kind, "channel")
}
