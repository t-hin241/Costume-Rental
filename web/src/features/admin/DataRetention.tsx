import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { useState } from 'react';
import { DataTable, type Column } from '../../components/DataTable';
import { QueryState, ReasonDialog, useAction } from '../../components/feedback';
import { Badge, Button, EmptyState, Notice, PageHeader, Pagination, Skeleton } from '../../components/ui';
import { adminApi } from '../../lib/api/endpoints';
import type { ClosureReview, ProfileReview } from '../../lib/api/types';
import { formatDateTime } from '../../lib/format';
import { retentionBlocker } from '../../lib/labels';

const pageSize = 20;

/** Decision D39: profiles of customer accounts unused for 24 months, for an admin to review. */
export default function DataRetention() {
  const [page, setPage] = useState(1);
  const [erasing, setErasing] = useState<ProfileReview | null>(null);
  const result = useQuery({
    queryKey: ['admin', 'profile-retention', { page }],
    queryFn: () => adminApi.profileRetention({ page, page_size: pageSize }),
    placeholderData: keepPreviousData,
  });
  const erase = useAction((reason: string) => adminApi.eraseProfile(erasing!.user_id, reason), {
    inline: true,
    success: 'Đã xóa họ tên và số điện thoại. Tài khoản, email và đơn thuê vẫn giữ nguyên.',
    invalidate: [['admin', 'profile-retention'], ['admin', 'users']],
    onSuccess: () => setErasing(null),
  });

  const columns: Column<ProfileReview>[] = [
    {
      key: 'customer', header: 'Khách',
      render: (r) => <span><span className="cell-title">{r.full_name}</span><span className="cell-sub">{r.email} · {r.phone}</span></span>,
    },
    { key: 'seen', header: 'Hoạt động cuối', render: (r) => formatDateTime(r.last_activity_at) },
    {
      key: 'blockers', header: 'Còn giữ vì',
      render: (r) => r.blockers.length === 0
        ? <span className="muted">Không còn gì</span>
        : <span className="row" style={{ gap: 4 }}>{r.blockers.map((b) => <Badge key={b} label={retentionBlocker[b]} />)}</span>,
    },
    {
      key: 'action', header: '',
      render: (r) => r.blockers.length === 0 && <Button variant="danger" size="sm" onClick={() => setErasing(r)}>Xóa hồ sơ</Button>,
    },
  ];

  return (
    <>
      <PageHeader title="Dữ liệu cá nhân" subtitle="Hồ sơ của khách không dùng tài khoản trong 24 tháng." />
      <Notice tone="info">
        Hệ thống không tự xóa hồ sơ. Xóa chỉ bỏ họ tên và số điện thoại; tài khoản, email, đơn thuê và sổ tiền vẫn giữ.
        Hội thoại hỗ trợ tự xóa sau 24 tháng kể từ khi đóng.
      </Notice>
      <div className="card">
        <QueryState query={result} skeleton={<Skeleton height={320} />}>
          {(data) => data.items.length === 0
            ? <EmptyState icon="users" title="Không có hồ sơ nào cần xem xét" />
            : <DataTable rows={data.items} columns={columns} rowKey={(r) => r.user_id} caption="Hồ sơ cần xem xét" />}
        </QueryState>
      </div>
      {result.data && <Pagination page={result.data} onChange={setPage} />}
      {erasing && (
        <ReasonDialog open title={`Xóa hồ sơ của ${erasing.full_name}`} confirmLabel="Xóa hồ sơ" danger onClose={() => setErasing(null)}
          pending={erase.isPending} error={erase.error} onConfirm={(reason) => erase.mutate(reason)} />
      )}
      <ClosureQueue />
    </>
  );
}

type Decision = { request: ClosureReview; complete: boolean } | null;

/** Decision D50: customers' requests to close their account, for an admin to carry out. */
function ClosureQueue() {
  const queue = useQuery({ queryKey: ['admin', 'account-closures'], queryFn: adminApi.closures });
  const [decision, setDecision] = useState<Decision>(null);
  const decide = useAction((reason: string) => (decision!.complete
    ? adminApi.completeClosure(decision!.request.id, reason)
    : adminApi.rejectClosure(decision!.request.id, reason)), {
    inline: true,
    success: decision?.complete ? 'Đã đóng tài khoản và xóa dữ liệu cá nhân.' : 'Đã từ chối yêu cầu.',
    invalidate: [['admin', 'account-closures'], ['admin', 'users'], ['admin', 'profile-retention']],
    onSuccess: () => setDecision(null),
  });
  const columns: Column<ClosureReview>[] = [
    { key: 'customer', header: 'Khách', render: (r) => <span><span className="cell-title">{r.full_name || r.email}</span><span className="cell-sub">{r.email}</span></span> },
    { key: 'at', header: 'Gửi lúc', render: (r) => formatDateTime(r.requested_at) },
    {
      key: 'blockers', header: 'Còn giữ vì',
      render: (r) => r.blockers.length === 0
        ? <span className="muted">Không còn gì</span>
        : <span className="row" style={{ gap: 4 }}>{r.blockers.map((b) => <Badge key={b} label={retentionBlocker[b]} />)}</span>,
    },
    {
      key: 'action', header: '',
      render: (r) => (
        <span className="row" style={{ gap: 6 }}>
          {r.blockers.length === 0 && <Button variant="danger" size="sm" onClick={() => setDecision({ request: r, complete: true })}>Đóng tài khoản</Button>}
          <Button variant="ghost" size="sm" onClick={() => setDecision({ request: r, complete: false })}>Từ chối</Button>
        </span>
      ),
    },
  ];
  return (
    <div className="stack" style={{ marginTop: 24 }}>
      <h2 className="h3">Yêu cầu đóng tài khoản</h2>
      <Notice tone="info">
        Đóng tài khoản: khách không đăng nhập được nữa; họ tên, SĐT, địa chỉ giao nhận, ghi chú liên hệ và ảnh khiếu nại bị xóa. Đơn thuê, sổ tiền, audit và email vẫn giữ.
      </Notice>
      <div className="card">
        <QueryState query={queue} skeleton={<Skeleton height={160} />}>
          {({ items }) => items.length === 0
            ? <EmptyState icon="users" title="Không có yêu cầu nào" />
            : <DataTable rows={items} columns={columns} rowKey={(r) => r.id} caption="Yêu cầu đóng tài khoản" />}
        </QueryState>
      </div>
      {decision && (
        <ReasonDialog open title={decision.complete ? `Đóng tài khoản ${decision.request.email}` : `Từ chối yêu cầu của ${decision.request.email}`}
          confirmLabel={decision.complete ? 'Đóng tài khoản' : 'Từ chối'} danger={decision.complete} onClose={() => setDecision(null)}
          description={decision.complete ? undefined : <p className="small muted">Khách thấy lý do này.</p>}
          pending={decide.isPending} error={decide.error} onConfirm={(reason) => decide.mutate(reason)} />
      )}
    </div>
  );
}
