package mail

import (
	"fmt"
	"time"

	"github.com/kvxa/go-getmail/internal/notify"
)

func (a *Account) notifyConnectionFailure(err error) {
	a.failureCount++
	if a.notifier == nil || a.failureCount < a.notifier.FailureThreshold() {
		return
	}
	if !a.lastConnectWarn.IsZero() && time.Since(a.lastConnectWarn) < a.notifier.Cooldown() {
		return
	}

	subject := fmt.Sprintf("%s 连接失败", a.Name)
	message := fmt.Sprintf(
		"账号 %s 连接失败已达 %d 次，将在 %s 后重试。错误信息：%s",
		a.Name,
		a.failureCount,
		a.reconnectDelayText(),
		notify.SingleLineError(err),
	)
	if a.sendNotification(subject, message) {
		a.lastConnectWarn = time.Now()
		a.alerting = true
	}
}

func (a *Account) notifyConnectionRecovered() {
	if a.failureCount == 0 {
		return
	}

	previousFailures := a.failureCount
	shouldNotify := a.alerting
	a.failureCount = 0
	a.alerting = false

	if a.notifier == nil || !shouldNotify {
		return
	}

	subject := fmt.Sprintf("%s 连接已恢复", a.Name)
	message := fmt.Sprintf("账号 %s 连接已恢复，此前连接失败 %d 次。", a.Name, previousFailures)
	if a.sendNotification(subject, message) {
		a.lastConnectWarn = time.Now()
	}
}

func (a *Account) notifyMessageHandlingFailure(err error) {
	if a.notifier == nil {
		return
	}
	if !a.lastHandleWarn.IsZero() && time.Since(a.lastHandleWarn) < a.notifier.Cooldown() {
		return
	}

	subject := fmt.Sprintf("%s 邮件处理失败", a.Name)
	message := fmt.Sprintf(
		"账号 %s 邮件处理失败，将在 %s 后重试。错误信息：%s",
		a.Name,
		a.reconnectDelayText(),
		notify.SingleLineError(err),
	)
	if a.sendNotification(subject, message) {
		a.lastHandleWarn = time.Now()
	}
}

func (a *Account) sendNotification(subject, message string) bool {
	ctx := a.ctx
	if err := a.notifier.Notify(ctx, subject, message); err != nil {
		a.log().Warnf("Notification failed: %v", err)
		return false
	}
	return true
}
