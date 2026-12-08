import { useQuery } from '@tanstack/react-query';
import { useState } from 'react';
import { Link } from 'react-router-dom';
import { QueryState } from '../../components/feedback';
import { Button, Card, EmptyState, PageHeader, Skeleton, StatusBadge } from '../../components/ui';
import { opsApi } from '../../lib/api/endpoints';
import type { BookingSummary, ConflictAlert, ContactNote, EndangeredBooking } from '../../lib/api/types';
import { formatDateTime, formatHours } from '../../lib/format';
import { conflictKind } from '../../lib/labels';
import { ContactLine, ReplaceAssetDialog } from '../bookings/late';

function BookingRef({ booking }: { booking: BookingSummary }) {
  return <Link className="cell-title mono" to={`/ops/bookings/${booking.id}`}>{booking.code}</Link>;
}

function LastContact({ note }: { note: ContactNote | null }) {
  if (!note) return <span className="cell-sub muted">Chưa ghi liên hệ khách.</span>;
  return <div className="cell-sub"><ContactLine note={note} /></div>;
}

type Replacing = { conflict: ConflictAlert; waiting: EndangeredBooking } | null;

export default function Alerts() {
  const alerts = useQuery({ queryKey: ['ops', 'alerts'], queryFn: opsApi.alerts, refetchInterval: 60_000 });
  const [replacing, setReplacing] = useState<Replacing>(null);
  return (
    <>
      <PageHeader title="Cảnh báo" subtitle="Đơn trả trễ, giao muộn và các đơn sau bị ảnh hưởng vì hàng chưa về." />
      <QueryState query={alerts} skeleton={<Skeleton height={380} />}>
        {(a) => {
          const none = a.overdue.length + a.conflicts.length === 0;
          if (none) return <EmptyState icon="check" title="Không có cảnh báo nào" />;
          return (
            <div className="stack">
              <Card title={`Trả trễ (${a.overdue.length})`}>
                {a.overdue.length === 0 && <p className="small muted">Không có đơn trả trễ.</p>}
                {a.overdue.map((o) => (
                  <div key={o.booking.id} className="item-row">
                    <div>
                      <BookingRef booking={o.booking} /> · {o.booking.customer.name}
                      <span className="cell-sub">{o.booking.customer.phone} · Hạn trả {formatDateTime(o.booking.due_at)} · Còn {o.items_out} món</span>
                      <LastContact note={o.last_contact} />
                    </div>
                    <StatusBadge status={{ label: `Trễ ${formatHours(o.overdue_hours)}`, tone: 'danger' }} />
                  </div>
                ))}
              </Card>
              <Card title={`Đơn bị ảnh hưởng vì hàng chưa về (${a.conflicts.length})`}>
                {a.conflicts.length === 0 && <p className="small muted">Không có xung đột lịch.</p>}
                {a.conflicts.length > 0 && (
                  <p className="small muted">Đổi tài sản cho đơn sau nếu còn tài sản cùng size. Nếu không còn, mở đơn để đổi size (sửa đơn, lỗi do cửa hàng), đổi lịch hoặc hủy.</p>
                )}
                {a.conflicts.map((c) => (
                  <div key={`${c.overdue_booking.id}-${c.asset_code}`} className="stack-sm" style={{ paddingBlock: 8 }}>
                    <div className="item-row">
                      <div>
                        <strong>{c.item_name}</strong> <span className="mono small">{c.asset_code}</span>
                        <span className="cell-sub">
                          {c.kind === 'LATE_DELIVERY' ? 'Giao muộn nên hạn trả lùi, đang ở đơn ' : 'Đang ở đơn '}
                          <BookingRef booking={c.overdue_booking} />
                        </span>
                        <LastContact note={c.last_contact} />
                      </div>
                      <StatusBadge status={conflictKind[c.kind]} />
                    </div>
                    {c.endangered.map((e) => (
                      <div key={e.booking.id} className="item-row" style={{ paddingInlineStart: 16 }}>
                        <div>
                          Cần cho <BookingRef booking={e.booking} /> (nhận {formatDateTime(e.booking.pickup_at)})
                          <LastContact note={e.last_contact} />
                        </div>
                        {e.allocation_id && e.actions.includes('replace_asset') && (
                          <Button size="sm" variant="outline" onClick={() => setReplacing({ conflict: c, waiting: e })}>Đổi tài sản</Button>
                        )}
                      </div>
                    ))}
                  </div>
                ))}
              </Card>
            </div>
          );
        }}
      </QueryState>
      {replacing?.waiting.allocation_id && (
        <ReplaceAssetDialog
          bookingId={replacing.waiting.booking.id}
          allocationId={replacing.waiting.allocation_id}
          label={`${replacing.conflict.item_name} (${replacing.conflict.asset_code}) cho đơn ${replacing.waiting.booking.code}`}
          onClose={() => setReplacing(null)}
        />
      )}
    </>
  );
}
