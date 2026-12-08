package notifications

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"webee_rentor/internal/businesstime"
	"webee_rentor/internal/identity"
	"webee_rentor/internal/money"
	"webee_rentor/internal/rentals"
)

// BookingMail writes the emails customers get about their bookings and queues
// them. It satisfies rentalsapp.Notifier.
type BookingMail struct {
	queue   *Queue
	shop    string
	loc     *time.Location
	emailOf func(ctx context.Context, id identity.UserID) (string, error)
}

// NewBookingMail builds the mailer. emailOf resolves the customer's address
// at send time, so no address is copied onto bookings.
func NewBookingMail(q *Queue, shopName string, emailOf func(ctx context.Context, id identity.UserID) (string, error)) (*BookingMail, error) {
	if q == nil || strings.TrimSpace(shopName) == "" || emailOf == nil {
		return nil, errors.New("notifications: BookingMail needs a queue, a shop name and an email lookup")
	}
	loc, err := businesstime.LoadLocation()
	if err != nil {
		return nil, err
	}
	return &BookingMail{queue: q, shop: shopName, loc: loc, emailOf: emailOf}, nil
}

// BookingChanged sends the email for a booking event. Events without a
// template send nothing. For a reschedule, deadline is the new pickup time.
func (m *BookingMail) BookingChanged(ctx context.Context, customer identity.UserID, code string, action rentals.Action, deadline time.Time) error {
	subject, body := "", ""
	switch action {
	case rentals.ActionConfirm:
		subject, body = "Đơn đã được xác nhận", fmt.Sprintf("Đơn %s của bạn đã được xác nhận.\n", code)
	case rentals.ActionCancel:
		subject, body = "Đơn đã bị hủy", fmt.Sprintf("Đơn %s đã bị hủy. Khoản được hoàn (nếu có) sẽ được xử lý sau khi cửa hàng duyệt.\n", code)
	case rentals.ActionExpire:
		subject, body = "Đơn đã hết hạn giữ hàng", fmt.Sprintf("Đơn %s đã hết thời gian giữ hàng nên không còn hiệu lực. Khoản đã thanh toán (nếu có) sẽ được hoàn sau khi cửa hàng duyệt.\n", code)
	case rentals.ActionReportMissing:
		subject = "Đơn còn món chưa trả"
		body = fmt.Sprintf("Đơn %s còn món chưa được trả. Vui lòng tìm lại và liên hệ cửa hàng trước %s (giờ Việt Nam).\n", code, deadline.In(m.loc).Format("15:04 02/01/2006"))
	case rentals.ActionComplete:
		subject, body = "Đơn đã hoàn tất", fmt.Sprintf("Đơn %s đã hoàn tất. Cảm ơn bạn đã thuê tại %s.\n", code, m.shop)
	case rentals.ActionReschedule:
		subject = "Cửa hàng đã đổi lịch đơn thuê"
		body = fmt.Sprintf("Cửa hàng đã đổi lịch đơn %s. Lịch nhận mới: %s (giờ Việt Nam). Vui lòng xem chi tiết trên trang đơn thuê.\n", code, deadline.In(m.loc).Format("15:04 02/01/2006"))
	default:
		return nil
	}
	email, err := m.emailOf(ctx, customer)
	if err != nil {
		return fmt.Errorf("booking %s customer email: %w", code, err)
	}
	return m.queue.Enqueue(Message{Kind: string(action), To: email, Subject: fmt.Sprintf("[%s] %s", m.shop, subject), Body: "Xin chào,\n\n" + body})
}

// ModificationChanged sends the email for a change request of a booking:
// quoted (with what to pay and until when), confirmed, rejected or expired.
// Other statuses send nothing.
func (m *BookingMail) ModificationChanged(ctx context.Context, customer identity.UserID, code string, status rentals.ModificationStatus, due money.Money, deadline time.Time) error {
	until := deadline.In(m.loc).Format("15:04 02/01/2006")
	subject, body := "", ""
	switch status {
	case rentals.ModQuoted:
		subject = "Yêu cầu thay đổi đơn đã có báo giá"
		body = fmt.Sprintf("Cửa hàng đã báo giá yêu cầu thay đổi đơn %s. Hàng được giữ đến %s (giờ Việt Nam); vui lòng xem và xác nhận trên trang đơn thuê trước thời điểm đó.\n", code, until)
	case rentals.ModAwaitingPayment:
		subject = "Yêu cầu thay đổi đơn chờ thanh toán"
		body = fmt.Sprintf("Cửa hàng đã báo giá yêu cầu thay đổi đơn %s. Vui lòng thanh toán thêm %s trước %s (giờ Việt Nam). Thay đổi được xác nhận ngay khi cửa hàng nhận đủ tiền; quá hạn thì đơn giữ nguyên như cũ.\n", code, formatVND(due), until)
	case rentals.ModConfirmed:
		subject, body = "Thay đổi đơn đã được xác nhận", fmt.Sprintf("Thay đổi của đơn %s đã được xác nhận. Khoản được hoàn (nếu có) sẽ được xử lý sau khi cửa hàng duyệt.\n", code)
	case rentals.ModRejected:
		subject, body = "Yêu cầu thay đổi đơn không được chấp nhận", fmt.Sprintf("Cửa hàng không thể thực hiện yêu cầu thay đổi đơn %s. Đơn giữ nguyên như trước; xem lý do trên trang đơn thuê.\n", code)
	case rentals.ModExpired:
		subject, body = "Yêu cầu thay đổi đơn đã hết hạn", fmt.Sprintf("Báo giá thay đổi đơn %s đã hết thời gian giữ hàng nên đơn giữ nguyên như trước. Khoản đã thanh toán cho thay đổi (nếu có) sẽ được hoàn sau khi cửa hàng duyệt.\n", code)
	default:
		return nil
	}
	email, err := m.emailOf(ctx, customer)
	if err != nil {
		return fmt.Errorf("booking %s customer email: %w", code, err)
	}
	kind := "modification_" + strings.ToLower(string(status))
	return m.queue.Enqueue(Message{Kind: kind, To: email, Subject: fmt.Sprintf("[%s] %s", m.shop, subject), Body: "Xin chào,\n\n" + body})
}

// formatVND writes an amount the way Vietnamese customers read it: 450.000đ.
func formatVND(v money.Money) string {
	digits := fmt.Sprintf("%d", max(v.Amount(), 0))
	var b strings.Builder
	for i, r := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(r)
	}
	return b.String() + "đ"
}
