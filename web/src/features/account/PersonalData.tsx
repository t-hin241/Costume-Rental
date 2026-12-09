import { useQuery } from '@tanstack/react-query';
import { useState } from 'react';
import { Modal, QueryState, useAction } from '../../components/feedback';
import { Badge, Button, Card, FormError, Notice, Skeleton, StatusBadge, btn } from '../../components/ui';
import { accountApi } from '../../lib/api/endpoints';
import { formatDateTime } from '../../lib/format';
import { closureStatus, retentionBlocker } from '../../lib/labels';

/**
 * The customer's own data (decision D50): download what the shop keeps,
 * and ask to close the account. An admin carries out the closure; the
 * server says what still blocks it.
 */
export function PersonalData() {
  const state = useQuery({ queryKey: ['account-closure'], queryFn: accountApi.closure });
  const [confirming, setConfirming] = useState(false);
  const request = useAction(() => accountApi.requestClosure(), {
    inline: true, success: 'Đã gửi yêu cầu đóng tài khoản.', invalidate: [['account-closure']], onSuccess: () => setConfirming(false),
  });
  const cancel = useAction(() => accountApi.cancelClosure(), { success: 'Đã rút yêu cầu.', invalidate: [['account-closure']] });
  return (
    <Card title="Dữ liệu của tôi">
      <div className="stack">
        <div>
          <a className={btn('outline')} href={accountApi.exportUrl()} download>Tải dữ liệu của tôi (JSON)</a>
          <p className="small muted">Gồm email, hồ sơ, đơn thuê và tiền, địa chỉ giao nhận, khiếu nại và yêu cầu hỗ trợ của bạn.</p>
        </div>
        <QueryState query={state} skeleton={<Skeleton height={80} />}>
          {(s) => {
            const open = s.request?.status === 'REQUESTED';
            return (
              <div className="stack-sm">
                <strong>Đóng tài khoản</strong>
                {s.request && (
                  <div className="row" style={{ gap: 8 }}>
                    <StatusBadge status={closureStatus[s.request.status]} />
                    <span className="small muted">Gửi lúc {formatDateTime(s.request.requested_at)}</span>
                    {s.request.status === 'REJECTED' && s.request.note && <span className="small">Lý do: {s.request.note}</span>}
                  </div>
                )}
                {open
                  ? <div><Button variant="ghost" size="sm" loading={cancel.isPending} onClick={() => cancel.mutate(undefined)}>Rút yêu cầu</Button></div>
                  : s.blockers.length > 0
                    ? (
                      <Notice tone="info" title="Chưa thể đóng tài khoản">
                        <span className="row" style={{ gap: 4 }}>{s.blockers.map((b) => <Badge key={b} label={retentionBlocker[b]} />)}</span>
                      </Notice>
                    )
                    : <div><Button variant="danger" size="sm" onClick={() => setConfirming(true)}>Yêu cầu đóng tài khoản</Button></div>}
              </div>
            );
          }}
        </QueryState>
      </div>
      {confirming && (
        <Modal open title="Yêu cầu đóng tài khoản" onClose={() => setConfirming(false)}>
          <div className="stack">
            <p>Sau khi cửa hàng xác nhận, bạn không đăng nhập được nữa và không mở lại được tài khoản này. Họ tên, số điện thoại, địa chỉ giao nhận và ảnh khiếu nại của bạn bị xóa.</p>
            <p className="small muted">Cửa hàng vẫn giữ đơn thuê, sổ tiền và email của tài khoản để đối chiếu. Bạn có thể rút yêu cầu trước khi cửa hàng xử lý.</p>
            <FormError error={request.error} />
            <div className="modal-actions">
              <Button variant="ghost" onClick={() => setConfirming(false)}>Quay lại</Button>
              <Button variant="danger" loading={request.isPending} onClick={() => request.mutate(undefined)}>Gửi yêu cầu</Button>
            </div>
          </div>
        </Modal>
      )}
    </Card>
  );
}
