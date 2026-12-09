import { useQuery } from '@tanstack/react-query';
import { useState, type FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { DataTable, type Column } from '../../components/DataTable';
import { QueryState, ReasonDialog, useAction } from '../../components/feedback';
import { Button, Card, EmptyState, Field, FormError, Input, Notice, PageHeader, Select, Skeleton, StatusBadge } from '../../components/ui';
import { adminApi } from '../../lib/api/endpoints';
import type { ClosedDayBooking, StoreCalendarAdmin, StoreClosure } from '../../lib/api/types';
import { businessToday, formatBusinessDate, formatDateTime } from '../../lib/format';
import { bookingStatus } from '../../lib/labels';

const weekdays = ['Chủ nhật', 'Thứ 2', 'Thứ 3', 'Thứ 4', 'Thứ 5', 'Thứ 6', 'Thứ 7'];
const mondayFirst = [1, 2, 3, 4, 5, 6, 0];
const queryKey = ['admin', 'store-calendar'];

/**
 * T11: the days the store is closed. Closures added here stop new bookings
 * on that day; bookings already placed keep their schedule (D25) and are
 * listed for staff to reschedule. Opening hours change only through the
 * configuration file.
 */
export default function StoreCalendar() {
  const calendar = useQuery({ queryKey, queryFn: adminApi.storeCalendar });
  return (
    <>
      <PageHeader title="Lịch cửa hàng" subtitle="Ngày nghỉ áp dụng cho nhận, trả và giao nhận tận nơi. Đơn đã đặt giữ nguyên lịch." />
      <QueryState query={calendar} skeleton={<Skeleton height={480} />}>
        {(c) => (
          <div className="stack">
            <Affected rows={c.affected_bookings} />
            <Closures title="Ngày nghỉ theo từng năm" hint="Tết, Giỗ Tổ và ngày nghỉ đột xuất. Nhập trước ngày đó ít nhất bằng thời gian khách được đặt trước."
              rows={c.closures} recurring={false} />
            <Closures title="Ngày nghỉ hằng năm" hint="Ngày lễ dương lịch, tự áp dụng mọi năm." rows={c.recurring_closures} recurring />
            <Hours slots={c.slots} />
          </div>
        )}
      </QueryState>
    </>
  );
}

function Affected({ rows }: { rows: ClosedDayBooking[] }) {
  const when = (at: string, hit: boolean) => (hit ? <strong>{formatDateTime(at)} (ngày nghỉ)</strong> : formatDateTime(at));
  const columns: Column<ClosedDayBooking>[] = [
    { key: 'code', header: 'Đơn', render: (b) => <Link className="link" to={`/ops/bookings/${b.id}`}>{b.code}</Link> },
    { key: 'status', header: 'Trạng thái', render: (b) => <StatusBadge status={bookingStatus[b.status]} /> },
    { key: 'pickup', header: 'Nhận', render: (b) => when(b.pickup_at, b.on_pickup) },
    { key: 'due', header: 'Trả', render: (b) => when(b.due_at, b.on_due) },
  ];
  return (
    <Card title="Đơn rơi vào ngày nghỉ">
      {rows.length === 0
        ? <p className="small muted">Không có đơn nào nhận hoặc trả vào ngày nghỉ.</p>
        : (
          <div className="stack">
            <Notice tone="warning">Các đơn này đặt trước khi có ngày nghỉ nên vẫn giữ lịch cũ. Liên hệ khách và đổi lịch trên trang đơn thuê.</Notice>
            <DataTable rows={rows} columns={columns} rowKey={(b) => b.id} caption="Đơn rơi vào ngày nghỉ" />
          </div>
        )}
    </Card>
  );
}

function Closures({ title, hint, rows, recurring }: { title: string; hint: string; rows: StoreClosure[]; recurring: boolean }) {
  const [removing, setRemoving] = useState<StoreClosure | null>(null);
  const remove = useAction((reason: string) => adminApi.removeClosure(recurring, removing!.date, reason), {
    inline: true, success: 'Đã bỏ ngày nghỉ.', invalidate: [queryKey], onSuccess: () => setRemoving(null),
  });
  const label = (date: string) => (recurring ? `Ngày ${date.slice(3)}/${date.slice(0, 2)}` : formatBusinessDate(date));
  const columns: Column<StoreClosure>[] = [
    { key: 'date', header: 'Ngày', render: (c) => <span className="cell-title">{label(c.date)}</span> },
    { key: 'reason', header: 'Lý do khách thấy', render: (c) => c.reason },
    { key: 'action', header: '', render: (c) => <Button variant="ghost" size="sm" onClick={() => setRemoving(c)}>Bỏ ngày nghỉ</Button> },
  ];
  return (
    <Card title={title}>
      <div className="stack">
        <p className="small muted">{hint}</p>
        {rows.length === 0
          ? <EmptyState icon="calendar" title="Chưa có ngày nghỉ" />
          : <DataTable rows={rows} columns={columns} rowKey={(c) => c.date} caption={title} />}
        <AddClosure recurring={recurring} />
      </div>
      {removing && (
        <ReasonDialog open title={`Bỏ ngày nghỉ ${label(removing.date)}`} confirmLabel="Bỏ ngày nghỉ" onClose={() => setRemoving(null)}
          description={<p className="small muted">Khách đặt được lại vào ngày này. Lý do lưu vào lịch sử thao tác.</p>}
          pending={remove.isPending} error={remove.error} onConfirm={(reason) => remove.mutate(reason)} />
      )}
    </Card>
  );
}

function AddClosure({ recurring }: { recurring: boolean }) {
  const [date, setDate] = useState('');
  const [month, setMonth] = useState('');
  const [day, setDay] = useState('');
  const [reason, setReason] = useState('');
  const value = recurring ? (month && day ? `${month}-${day}` : '') : date;
  const add = useAction(() => adminApi.addClosure(recurring, { date: value, reason: reason.trim() }), {
    inline: true,
    invalidate: [queryKey],
    success: (r) => (r.affected_bookings.length > 0
      ? `Đã thêm ngày nghỉ. ${r.affected_bookings.length} đơn rơi vào ngày này cần đổi lịch.`
      : 'Đã thêm ngày nghỉ.'),
    onSuccess: () => { setDate(''); setMonth(''); setDay(''); setReason(''); },
  });
  const submit = (e: FormEvent) => { e.preventDefault(); add.mutate(undefined); };
  const pad = (n: number) => String(n).padStart(2, '0');
  return (
    <form className="stack" onSubmit={submit}>
      <div className="form-grid">
        {recurring
          ? (
            <>
              <Field label="Tháng" required>
                <Select value={month} required onChange={(e) => setMonth(e.target.value)}>
                  <option value="">Chọn tháng</option>
                  {Array.from({ length: 12 }, (_, i) => <option key={i} value={pad(i + 1)}>Tháng {i + 1}</option>)}
                </Select>
              </Field>
              <Field label="Ngày" required>
                <Select value={day} required onChange={(e) => setDay(e.target.value)}>
                  <option value="">Chọn ngày</option>
                  {Array.from({ length: 31 }, (_, i) => <option key={i} value={pad(i + 1)}>{i + 1}</option>)}
                </Select>
              </Field>
            </>
          )
          : (
            <Field label="Ngày nghỉ" required>
              <Input type="date" min={businessToday()} value={date} required onChange={(e) => setDate(e.target.value)} />
            </Field>
          )}
        <Field label="Lý do khách thấy" required hint="Hiện trên lịch đặt đơn, ví dụ Tết Nguyên đán.">
          <Input value={reason} maxLength={200} required onChange={(e) => setReason(e.target.value)} />
        </Field>
      </div>
      <FormError error={add.error} />
      <div><Button type="submit" variant="outline" loading={add.isPending} disabled={!value || !reason.trim()}>Thêm ngày nghỉ</Button></div>
    </form>
  );
}

function Hours({ slots }: { slots: StoreCalendarAdmin['slots'] }) {
  const of = (kind: 'COUNTER' | 'DELIVERY', weekday: number) =>
    slots.filter((s) => s.kind === kind && s.weekday === weekday).map((s) => `${s.start}–${s.end}`).join(', ') || 'Nghỉ';
  const rows = mondayFirst.map((d) => ({ d, counter: of('COUNTER', d), delivery: of('DELIVERY', d) }));
  const hasDelivery = slots.some((s) => s.kind === 'DELIVERY');
  const columns: Column<(typeof rows)[number]>[] = [
    { key: 'day', header: 'Thứ', render: (r) => weekdays[r.d] },
    { key: 'counter', header: 'Nhận/trả tại quầy', render: (r) => r.counter },
    ...(hasDelivery ? [{ key: 'delivery', header: 'Khung giao/lấy tận nơi', render: (r: (typeof rows)[number]) => r.delivery }] : []),
  ];
  return (
    <Card title="Giờ nhận/trả hằng tuần">
      <div className="stack">
        <p className="small muted">Đổi giờ bằng file cấu hình (<code>cmd/policy</code>), vì hạn trả của mọi gói phải rơi đúng đầu một giờ nhận.</p>
        <DataTable rows={rows} columns={columns} rowKey={(r) => String(r.d)} caption="Giờ nhận/trả hằng tuần" />
      </div>
    </Card>
  );
}
