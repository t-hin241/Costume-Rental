import { useQuery } from '@tanstack/react-query';
import { useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { QueryState } from '../../components/feedback';
import { Card, EmptyState, PageHeader, Pagination, Skeleton, StatusBadge, Tabs } from '../../components/ui';
import { complaintApi, deliveryApi } from '../../lib/api/endpoints';
import { formatDateTime } from '../../lib/format';
import { complaintKind, complaintStatus } from '../../lib/labels';
import { DeliveryTaskCard } from '../bookings/delivery';

/** Delivery complaints waiting for staff: decide, then replace or refund on the booking (D20). */
function ComplaintQueue() {
  const queue = useQuery({ queryKey: ['complaints', 'queue'], queryFn: complaintApi.queue, refetchInterval: 60_000 });
  return (
    <QueryState query={queue} skeleton={<Skeleton height={80} />}>
      {({ items }) => items.length === 0 ? null : (
        <Card title={`Khiếu nại sau khi nhận hàng (${items.length})`}>
          <div className="stack-sm">
            {items.map((c) => (
              <div key={c.id} className="item-row">
                <div>
                  <Link className="cell-title mono" to={`/ops/bookings/${c.booking_id}`}>{c.booking.code}</Link> · {complaintKind[c.kind]}
                  <span className="cell-sub">{c.booking.customer.name} · {formatDateTime(c.raised_at)} · {c.items.map((i) => i.asset_code).join(', ')}</span>
                </div>
                <StatusBadge status={complaintStatus[c.status]} />
              </div>
            ))}
          </div>
        </Card>
      )}
    </QueryState>
  );
}

/** Every shipment by window: those still needing work first (decision D43). */
export default function Deliveries() {
  const [params] = useSearchParams();
  const [scope, setScope] = useState<'open' | 'to_book' | 'all'>(params.get('to_book') ? 'to_book' : 'open');
  const [page, setPage] = useState(1);
  const board = useQuery({
    queryKey: ['deliveries', 'board', scope, page],
    queryFn: () => deliveryApi.board({ open: scope !== 'all', to_book: scope === 'to_book', page, page_size: 20 }),
  });
  return (
    <>
      <PageHeader title="Giao nhận" subtitle="Tạo vận đơn trên ứng dụng của hãng, rồi ghi lại mã và trạng thái ở đây." />
      <div className="stack">
        <ComplaintQueue />
        <Tabs label="Phạm vi" value={scope} onChange={(v) => { setScope(v); setPage(1); }}
          options={[{ value: 'open', label: 'Cần xử lý' }, { value: 'to_book', label: 'Cần đặt vận đơn lấy hàng' }, { value: 'all', label: 'Tất cả' }]} />
        <QueryState query={board} skeleton={<Skeleton height={260} />}>
          {(data) => data.items.length === 0 ? <EmptyState icon="truck" title="Không có vận đơn nào cần xử lý" /> : (
            <div className="stack">
              {data.items.map((t) => <Card key={t.id}><DeliveryTaskCard task={t} showBooking /></Card>)}
              <Pagination page={data} onChange={setPage} />
            </div>
          )}
        </QueryState>
      </div>
    </>
  );
}
