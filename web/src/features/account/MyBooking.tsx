import { useQuery } from '@tanstack/react-query';
import { useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { QueryState, ReasonDialog, useAction } from '../../components/feedback';
import { Button, Card, DefinitionList, Notice, PageHeader, Skeleton, StatusBadge, btn } from '../../components/ui';
import { bookingApi, storeApi } from '../../lib/api/endpoints';
import type { BookingDetail } from '../../lib/api/types';
import { formatMoney } from '../../lib/format';
import { bookingStatus, paymentState } from '../../lib/labels';
import { ComplaintDialog, ComplaintList } from '../bookings/complaints';
import { DeliveryTracking } from '../bookings/delivery';
import { RescheduleDialog } from '../bookings/late';
import { ChangeDialog, ModificationCard, ModificationHistory } from '../bookings/modification';
import { BookingLines, BookingStepper, FinanceSummary, HoldCountdown, PaymentHistory, TransitionList, scheduleFacts } from '../bookings/parts';
import { PayOnline } from '../payment/PayOnline';

export default function MyBooking() {
  const { id = '' } = useParams();
  const booking = useQuery({ queryKey: ['bookings', 'detail', id], queryFn: () => bookingApi.get(id) });
  return (
    <QueryState query={booking} skeleton={<Skeleton height={420} />}>
      {(b) => <BookingView booking={b} />}
    </QueryState>
  );
}

function BookingView({ booking }: { booking: BookingDetail }) {
  const [dialog, setDialog] = useState<'cancel' | 'reschedule' | 'modify' | 'extend' | 'complain' | null>(null);
  const store = useQuery({ queryKey: ['store-info'], queryFn: storeApi.info, staleTime: 5 * 60_000, retry: false });
  const pendingHold = booking.status === 'PENDING_CONFIRMATION' && booking.hold_expires_at;
  const owes = booking.finance.outstanding.amount > 0;

  return (
    <>
      <PageHeader
        back={{ to: '/account/bookings', label: 'Đơn thuê của tôi' }}
        title={booking.headline}
        subtitle={<><span className="mono">{booking.code}</span> · {booking.item_count} món</>}
        actions={<div className="row"><StatusBadge status={bookingStatus[booking.status]} /><StatusBadge status={paymentState[booking.payment_state]} /></div>}
      />
      <div className="stack">
        <Card><BookingStepper status={booking.status} /></Card>
        {pendingHold && <HoldCountdown expiresAt={pendingHold} />}
        {booking.is_overdue && <Notice tone="danger" title="Đơn đã quá hạn trả">Vui lòng trả hàng sớm nhất có thể hoặc liên hệ cửa hàng.</Notice>}
        {owes && store.data && !store.data.online_payment_available && booking.status !== 'CANCELLED' && booking.status !== 'EXPIRED' && (
          <Notice tone="brand" title={`Còn ${formatMoney(booking.finance.outstanding)} cần thanh toán`}>{store.data.payment_instructions}</Notice>
        )}
        {store.data?.online_payment_available && booking.payment_options.length > 0 && <PayOnline booking={booking} channels={store.data.payment_channels} />}
        {booking.modification && <Card><ModificationCard booking={booking} modification={booking.modification} staff={false} /></Card>}
        {booking.actions.includes('complain') && (
          <Notice tone="info" title="Hàng nhận được có vấn đề?">
            Thiếu món, sai món/size hoặc hỏng khi nhận: hãy báo cho cửa hàng ngay.{' '}
            <Button size="sm" variant="outline" onClick={() => setDialog('complain')}>Báo sự cố khi nhận hàng</Button>
          </Notice>
        )}
        {booking.complaints.length > 0 && <Card title="Báo sự cố khi nhận hàng"><ComplaintList complaints={booking.complaints} /></Card>}
        <div className="split">
          <div className="stack">
            {(booking.outbound === 'COURIER' || booking.return === 'COURIER') && <DeliveryTracking bookingId={booking.id} />}
            <Card title="Trang phục"><BookingLines booking={booking} /></Card>
            <Card title="Lịch sử đơn"><TransitionList transitions={booking.transitions} /></Card>
            <Card title="Các lần thay đổi đơn"><ModificationHistory bookingId={booking.id} /></Card>
          </div>
          <div className="stack">
            <Card title="Lịch thuê"><DefinitionList items={scheduleFacts(booking)} /></Card>
            <Card title="Chi phí"><FinanceSummary finance={booking.finance} /></Card>
            <Card title="Giao dịch"><PaymentHistory finance={booking.finance} /></Card>
            {(['reschedule', 'cancel', 'modify', 'extend'] as const).some((a) => booking.actions.includes(a)) && (
              <div className="action-bar">
                {booking.actions.includes('modify') && <Button variant="outline" onClick={() => setDialog('modify')}>Đổi size, bộ hoặc gói</Button>}
                {booking.actions.includes('extend') && <Button variant="outline" onClick={() => setDialog('extend')}>Xin gia hạn</Button>}
                {booking.actions.includes('reschedule') && <Button variant="outline" onClick={() => setDialog('reschedule')}>Đổi lịch</Button>}
                {booking.actions.includes('cancel') && <Button variant="ghost" onClick={() => setDialog('cancel')}>Hủy đơn</Button>}
              </div>
            )}
            <Link className={btn('ghost', 'sm')} to={`/account/support?booking=${booking.code}`}>Cần hỗ trợ với đơn này?</Link>
          </div>
        </div>
      </div>
      {dialog === 'cancel' && <CancelDialog booking={booking} onClose={() => setDialog(null)} />}
      {dialog === 'reschedule' && <RescheduleDialog booking={booking} onClose={() => setDialog(null)} />}
      {(dialog === 'modify' || dialog === 'extend') && <ChangeDialog booking={booking} mode={dialog} staff={false} onClose={() => setDialog(null)} />}
      {dialog === 'complain' && <ComplaintDialog booking={booking} onClose={() => setDialog(null)} />}
    </>
  );
}

function CancelDialog({ booking, onClose }: { booking: BookingDetail; onClose: () => void }) {
  const preview = useQuery({ queryKey: ['cancellation-preview', booking.id], queryFn: () => bookingApi.cancellationPreview(booking.id), staleTime: 0 });
  const cancel = useAction((note: string) => bookingApi.cancel(booking.id, 'CUSTOMER_REQUEST', note), {
    inline: true, success: 'Đã hủy đơn thuê.', invalidate: [['bookings']], onSuccess: onClose,
  });
  return (
    <ReasonDialog open title="Hủy đơn thuê" confirmLabel="Xác nhận hủy" danger onClose={onClose} pending={cancel.isPending} error={cancel.error}
      onConfirm={(note) => cancel.mutate(note)}
      description={(
        <QueryState query={preview} skeleton={<Skeleton height={90} />}>
          {(p) => (
            <DefinitionList items={[
              { label: 'Phí hủy', value: `${formatMoney(p.fee)} (${p.fee_percent}%)` },
              { label: 'Số tiền được hoàn', value: formatMoney(p.refund) },
              ...(p.owed.amount > 0 ? [{ label: 'Còn phải trả', value: formatMoney(p.owed) }] : []),
            ]} />
          )}
        </QueryState>
      )} />
  );
}
