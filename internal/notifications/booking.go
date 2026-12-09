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
	"webee_rentor/internal/platform/postgres"
	"webee_rentor/internal/rentals"
)

// EmailLookup resolves a customer's address inside the caller's transaction,
// so no address is copied onto bookings.
type EmailLookup func(ctx context.Context, q postgres.Querier, id identity.UserID) (string, error)

// BookingMail writes the emails about bookings into the caller's
// transaction: to customers, and to the shop's own address for what staff
// must act on (decision D49). It satisfies rentalsapp.Notifier.
type BookingMail struct {
	out      Writer
	shop     string
	shopTo   string
	howToPay string
	loc      *time.Location
	emailOf  EmailLookup
}

// NewBookingMail builds the mailer. shopEmail receives the staff emails;
// empty sends none. howToPay is the shop's payment instructions
// (SHOP_PAYMENT_INSTRUCTIONS), quoted in the email about a new booking;
// empty leaves them out.
func NewBookingMail(out Writer, shopName, shopEmail, howToPay string, emailOf EmailLookup) (*BookingMail, error) {
	if out == nil || strings.TrimSpace(shopName) == "" || emailOf == nil {
		return nil, errors.New("notifications: BookingMail needs an outbox, a shop name and an email lookup")
	}
	loc, err := businesstime.LoadLocation()
	if err != nil {
		return nil, err
	}
	return &BookingMail{out: out, shop: shopName, shopTo: strings.TrimSpace(shopEmail), howToPay: strings.TrimSpace(howToPay), loc: loc, emailOf: emailOf}, nil
}

func (m *BookingMail) local(t time.Time) string { return t.In(m.loc).Format("15:04 02/01/2006") }

// toCustomer writes one email to the booking's customer.
func (m *BookingMail) toCustomer(ctx context.Context, q postgres.Querier, customer identity.UserID, code, kind, key, subject, body string) error {
	email, err := m.emailOf(ctx, q, customer)
	if err != nil {
		return fmt.Errorf("booking %s customer email: %w", code, err)
	}
	return m.out.Put(ctx, q, key, Message{Kind: kind, To: email, Subject: fmt.Sprintf("[%s] %s", m.shop, subject), Body: "Xin chào,\n\n" + body})
}

// toShop writes one email to the shop's address, if one is set.
func (m *BookingMail) toShop(ctx context.Context, q postgres.Querier, kind, subject, body string) error {
	if m.shopTo == "" {
		return nil
	}
	return m.out.Put(ctx, q, "", Message{Kind: kind, To: m.shopTo, Subject: fmt.Sprintf("[%s] %s", m.shop, subject), Body: body})
}

// BookingChanged writes the email for a booking event. Events without a
// template write nothing. For a reschedule, deadline is the new pickup time.
func (m *BookingMail) BookingChanged(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, action rentals.Action, deadline time.Time) error {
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
		body = fmt.Sprintf("Đơn %s còn món chưa được trả. Vui lòng tìm lại và liên hệ cửa hàng trước %s (giờ Việt Nam).\n", code, m.local(deadline))
	case rentals.ActionComplete:
		subject, body = "Đơn đã hoàn tất", fmt.Sprintf("Đơn %s đã hoàn tất. Cảm ơn bạn đã thuê tại %s.\n", code, m.shop)
	case rentals.ActionReschedule:
		subject = "Cửa hàng đã đổi lịch đơn thuê"
		body = fmt.Sprintf("Cửa hàng đã đổi lịch đơn %s. Lịch nhận mới: %s (giờ Việt Nam). Vui lòng xem chi tiết trên trang đơn thuê.\n", code, m.local(deadline))
	default:
		return nil
	}
	return m.toCustomer(ctx, q, customer, code, string(action), "", subject, body)
}

// ModificationChanged writes the email for a change request of a booking:
// quoted (with what to pay and until when), confirmed, rejected or expired.
// Other statuses write nothing.
func (m *BookingMail) ModificationChanged(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, status rentals.ModificationStatus, due money.Money, deadline time.Time) error {
	until := m.local(deadline)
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
	return m.toCustomer(ctx, q, customer, code, "modification_"+strings.ToLower(string(status)), "", subject, body)
}

// Remind writes a reminder before a milestone (D49). The reminder's key
// makes a second write for the same milestone a no-op.
func (m *BookingMail) Remind(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, r rentals.Reminder) error {
	subject, body := "", ""
	switch r.Kind {
	case rentals.RemindPickup:
		subject = "Nhắc lịch nhận đơn thuê"
		body = fmt.Sprintf("Đơn %s sẽ được nhận hoặc giao lúc %s (giờ Việt Nam). Vui lòng xem chi tiết và số tiền còn phải thanh toán trước khi nhận trên trang đơn thuê. Nếu không thể nhận, hãy báo cửa hàng sớm.\n", code, m.local(r.At))
	case rentals.RemindDue:
		subject = "Nhắc hạn trả đơn thuê"
		body = fmt.Sprintf("Đơn %s đến hạn trả lúc %s (giờ Việt Nam). Trả sau hạn có thể bị tính phí trễ theo chính sách của cửa hàng.\n", code, m.local(r.At))
	case rentals.RemindOverdue:
		subject = fmt.Sprintf("Đơn thuê đã quá hạn trả (nhắc lần %d)", r.Round)
		body = fmt.Sprintf("Đơn %s đã quá hạn trả (hạn %s, giờ Việt Nam) mà còn món chưa trả. Vui lòng trả hàng sớm nhất có thể hoặc liên hệ cửa hàng. Phí trễ được tính theo chính sách của cửa hàng.\n", code, m.local(r.At))
	default:
		return nil
	}
	return m.toCustomer(ctx, q, customer, code, "remind_"+strings.ToLower(string(r.Kind)), r.Key, subject, body)
}

// RefundPaid tells the customer a refund went out.
func (m *BookingMail) RefundPaid(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, amount money.Money) error {
	return m.toCustomer(ctx, q, customer, code, "refund_paid", "", "Cửa hàng đã hoàn tiền",
		fmt.Sprintf("Cửa hàng đã chi hoàn %s cho đơn %s. Thời gian tiền về tài khoản tùy ngân hàng hoặc phương thức nhận.\n", formatVND(amount), code))
}

var feeNames = map[rentals.FeeKind]string{
	rentals.FeeLateReturn: "phí trả trễ", rentals.FeeCleaning: "phí vệ sinh", rentals.FeeDamageRepair: "phí sửa chữa hư hỏng",
	rentals.FeeDamageReplacement: "phí thay thế món hỏng", rentals.FeeLostItem: "phí mất món", rentals.FeeRedelivery: "phí giao lại",
}

// FeeApproved tells the customer an after-rental fee was approved.
func (m *BookingMail) FeeApproved(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, kind rentals.FeeKind, amount money.Money) error {
	name, ok := feeNames[kind]
	if !ok {
		name = "phí phát sinh"
	}
	return m.toCustomer(ctx, q, customer, code, "fee_approved", "", "Phí phát sinh của đơn thuê",
		fmt.Sprintf("Đơn %s có %s %s đã được duyệt. Căn cứ và số tiền còn phải thanh toán (nếu có) xem trên trang đơn thuê; phí được trừ vào tiền bảo đảm nếu có.\n", code, name, formatVND(amount)))
}

// ComplaintDecided tells the customer what the shop did with their delivery
// complaint; the shop's note is on the booking page.
func (m *BookingMail) ComplaintDecided(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, status rentals.ComplaintStatus) error {
	subject, body := "", ""
	switch status {
	case rentals.ComplaintAccepted:
		subject, body = "Khiếu nại giao hàng đã được chấp nhận", fmt.Sprintf("Cửa hàng đã chấp nhận khiếu nại giao hàng của đơn %s và sẽ giao bù hoặc hoàn tiền thuê. Nếu có món cần thu hồi, shipper sẽ đến lấy miễn phí.\n", code)
	case rentals.ComplaintRejected:
		subject, body = "Khiếu nại giao hàng không được chấp nhận", fmt.Sprintf("Cửa hàng không chấp nhận khiếu nại giao hàng của đơn %s. Lý do xem trên trang đơn thuê.\n", code)
	case rentals.ComplaintReplaced:
		subject, body = "Cửa hàng đã giao bù", fmt.Sprintf("Cửa hàng đã gửi món thay thế cho đơn %s, miễn phí giao. Theo dõi vận đơn trên trang đơn thuê.\n", code)
	case rentals.ComplaintRefunded:
		subject, body = "Cửa hàng hoàn tiền thuê theo khiếu nại", fmt.Sprintf("Cửa hàng đã giảm tiền thuê của đơn %s cho các món bị ảnh hưởng. Khoản hoàn (nếu có) được chi sau khi duyệt.\n", code)
	default:
		return nil
	}
	return m.toCustomer(ctx, q, customer, code, "complaint_"+strings.ToLower(string(status)), "", subject, body)
}

// BookingPlaced tells the customer their new booking is held until
// holdUntil and what to pay to keep it (T11). With automatic confirmation
// the booking confirms itself once due is received; otherwise staff
// confirm it.
func (m *BookingMail) BookingPlaced(ctx context.Context, q postgres.Querier, customer identity.UserID, code string, mode rentals.ConfirmMode, due money.Money, holdUntil time.Time) error {
	until := m.local(holdUntil)
	var subject, body string
	switch {
	case mode == rentals.ConfirmAuto && due.IsPositive():
		subject = "Đơn đã được tạo, chờ thanh toán"
		body = fmt.Sprintf("Đơn %s đang được giữ hàng đến %s (giờ Việt Nam). Vui lòng thanh toán %s trước thời điểm đó; đơn được xác nhận ngay khi cửa hàng nhận đủ tiền. Quá hạn mà chưa thanh toán thì đơn hết hiệu lực.\n", code, until, formatVND(due))
	case due.IsPositive():
		subject = "Đơn đã được tạo, chờ xác nhận"
		body = fmt.Sprintf("Đơn %s đang chờ cửa hàng xác nhận; hàng được giữ đến %s (giờ Việt Nam). Cần thanh toán %s trước thời điểm đó để cửa hàng xác nhận đơn.\n", code, until, formatVND(due))
	default:
		subject = "Đơn đã được tạo, chờ xác nhận"
		body = fmt.Sprintf("Đơn %s đang chờ cửa hàng xác nhận; hàng được giữ đến %s (giờ Việt Nam).\n", code, until)
	}
	if due.IsPositive() && m.howToPay != "" {
		body += "\nCách thanh toán: " + m.howToPay + "\n"
	}
	return m.toCustomer(ctx, q, customer, code, "booking_placed", "", subject, body)
}

// ShopNewBooking tells the shop about a new booking it has to act on before
// holdUntil (T11): record the customer's payment when the booking confirms
// itself, or confirm it when staff confirm. A shop run by one person would
// otherwise learn of a bank transfer only after the hold had ended.
func (m *BookingMail) ShopNewBooking(ctx context.Context, q postgres.Querier, code string, mode rentals.ConfirmMode, due money.Money, holdUntil time.Time) error {
	until := m.local(holdUntil)
	if mode == rentals.ConfirmAuto && due.IsPositive() {
		return m.toShop(ctx, q, "shop_new_booking", "Đơn mới chờ thanh toán",
			fmt.Sprintf("Có đơn mới %s chờ khách thanh toán %s trước %s (giờ Việt Nam). Khi nhận được tiền, ghi nhận khoản thu trên trang vận hành trước thời điểm đó: đơn tự xác nhận khi đủ tiền, quá hạn thì đơn hết hiệu lực.\n", code, formatVND(due), until))
	}
	return m.toShop(ctx, q, "shop_new_booking", "Đơn mới chờ xác nhận",
		fmt.Sprintf("Có đơn mới %s chờ nhân viên xác nhận trước %s (giờ Việt Nam). Mở trang vận hành để xem và xác nhận.\n", code, until))
}

// ShopNewComplaint tells the shop a customer reported a delivery problem.
func (m *BookingMail) ShopNewComplaint(ctx context.Context, q postgres.Querier, code string, kind rentals.ComplaintKind) error {
	what := map[rentals.ComplaintKind]string{rentals.ComplaintMissingItem: "thiếu món", rentals.ComplaintWrongItem: "sai món hoặc sai size", rentals.ComplaintDamagedOnArrival: "hỏng khi nhận"}[kind]
	return m.toShop(ctx, q, "shop_new_complaint", "Khiếu nại giao hàng mới",
		fmt.Sprintf("Đơn %s có khiếu nại giao hàng mới (%s). Mở trang Giao nhận để xác minh và xử lý.\n", code, what))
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
