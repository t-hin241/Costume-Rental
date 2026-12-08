import { useQuery } from '@tanstack/react-query';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Modal, QueryState, ReasonDialog, useAction } from '../../components/feedback';
import { Button, Checkbox, DefinitionList, Field, FormError, Input, Notice, Select, Skeleton, StatusBadge, Textarea } from '../../components/ui';
import { ApiError } from '../../lib/api/client';
import { bookingApi, catalogApi, modificationApi, storeApi } from '../../lib/api/endpoints';
import type { BookingDetail, BookingLine, LineChangeInput, Modification, ModificationAction, PaymentMethod } from '../../lib/api/types';
import { formatDateTime, formatMoney } from '../../lib/format';
import { changeKind, modificationActionLabel, modificationStatus, paymentMethod } from '../../lib/labels';
import { HoldCountdown } from './parts';

// Booking changes (decisions D10, D14). Every price, hold and permission comes
// from the backend: buttons follow `actions`, amounts are shown as returned.

const invalidate = [['bookings'], ['ops'], ['modifications']];

/** The codes after which a customer may still send the change to the store. */
const sendableToStore = ['rentals.self_service_closed', 'rentals.self_service_size_changes_used', 'inventory.insufficient'];

function Change({ before, after }: { before: string; after: string | null }) {
  if (after === null || after === before) return <span>{before}</span>;
  return <span>{before} <span aria-hidden="true">→</span><span className="sr-only">đổi thành</span> <strong>{after}</strong></span>;
}

function moneyChange(before: Modification['rent_before'], after: Modification['rent_after']) {
  return <Change before={formatMoney(before)} after={after ? formatMoney(after) : null} />;
}

/** The open (or a past) change of a booking with what the reader may do now. */
export function ModificationCard({ booking, modification, staff }: { booking: BookingDetail; modification: Modification; staff: boolean }) {
  const [dialog, setDialog] = useState<'reject' | 'payment' | null>(null);
  const m = modification;
  const store = useQuery({ queryKey: ['store-info'], queryFn: storeApi.info, staleTime: 5 * 60_000, retry: false, enabled: !staff });
  const quote = useAction(() => modificationApi.quote(m.id), { success: 'Đã báo giá và giữ hàng.', invalidate });
  const confirm = useAction(() => modificationApi.confirm(m.id), { success: 'Đã áp dụng thay đổi cho đơn.', invalidate });
  const cancel = useAction(() => modificationApi.cancel(m.id, ''), { success: 'Đã rút yêu cầu thay đổi.', invalidate });
  const busy = quote.isPending || confirm.isPending || cancel.isPending;
  const run: Record<ModificationAction, () => void> = {
    quote: () => quote.mutate(undefined),
    confirm: () => confirm.mutate(undefined),
    cancel: () => cancel.mutate(undefined),
    reject: () => setDialog('reject'),
    record_payment: () => setDialog('payment'),
  };
  const open = m.status === 'REQUESTED' || m.status === 'QUOTED' || m.status === 'AWAITING_PAYMENT';
  const facts = [
    { label: 'Loại thay đổi', value: m.kinds.map((k) => changeKind[k]).join(', ') },
    { label: 'Người yêu cầu', value: `${m.requested_by} · ${formatDateTime(m.created_at)}` },
    ...(m.reason ? [{ label: 'Lý do', value: m.reason }] : []),
    ...(m.store_fault ? [{ label: 'Lỗi do cửa hàng', value: 'Có, giá không tăng so với đơn cũ' }] : []),
    { label: 'Gói thuê', value: <Change before={m.package_before} after={m.package_after} /> },
    { label: 'Hạn trả', value: <Change before={formatDateTime(m.due_at_before)} after={m.due_at_after ? formatDateTime(m.due_at_after) : null} /> },
    { label: 'Tiền thuê', value: moneyChange(m.rent_before, m.rent_after) },
    { label: 'Tiền bảo đảm', value: moneyChange(m.security_before, m.security_after) },
    ...(m.required_payment.amount > 0 ? [{ label: 'Phải trả thêm trước khi áp dụng', value: formatMoney(m.required_payment) }] : []),
    ...(m.paid.amount > 0 ? [{ label: 'Đã trả cho thay đổi', value: formatMoney(m.paid) }] : []),
  ];

  return (
    <div className="stack">
      <div className="row between">
        <strong>Yêu cầu thay đổi đơn</strong>
        <StatusBadge status={modificationStatus[m.status]} />
      </div>
      {m.lines.length > 0 && (
        <ul className="stack-sm small">
          {m.lines.map((l) => (
            <li key={l.line_id}><Change before={l.before} after={l.after} /></li>
          ))}
        </ul>
      )}
      <DefinitionList items={facts} />
      {open && m.hold_expires_at && <HoldCountdown expiresAt={m.hold_expires_at} />}
      {m.status === 'REQUESTED' && !staff && (
        <Notice tone="info">Cửa hàng sẽ kiểm tra hàng và báo giá. Đơn giữ nguyên như cũ cho đến khi thay đổi được áp dụng.</Notice>
      )}
      {m.status === 'AWAITING_PAYMENT' && !staff && (
        <Notice tone="brand" title={`Thanh toán thêm ${formatMoney(m.required_payment)} để áp dụng thay đổi`}>
          {store.data?.payment_instructions} Thay đổi được áp dụng ngay khi cửa hàng nhận đủ tiền; hết thời gian giữ hàng thì đơn giữ nguyên.
        </Notice>
      )}
      {m.decision_note && <Notice tone="danger" title="Lý do từ chối">{m.decision_note}</Notice>}
      {m.actions.length > 0 && (
        <div className="action-bar">
          {m.actions.map((a, i) => (
            <Button key={a} variant={i === 0 && a !== 'cancel' && a !== 'reject' ? 'primary' : 'outline'} disabled={busy} onClick={run[a]}>
              {modificationActionLabel[a]}
            </Button>
          ))}
        </div>
      )}
      {dialog === 'reject' && <RejectDialog modification={m} onClose={() => setDialog(null)} />}
      {dialog === 'payment' && <ChangePaymentDialog booking={booking} modification={m} onClose={() => setDialog(null)} />}
    </div>
  );
}

function RejectDialog({ modification, onClose }: { modification: Modification; onClose: () => void }) {
  const reject = useAction((note: string) => modificationApi.reject(modification.id, note), {
    inline: true, success: 'Đã từ chối yêu cầu thay đổi.', invalidate, onSuccess: onClose,
  });
  return (
    <ReasonDialog open title="Từ chối yêu cầu thay đổi" confirmLabel="Từ chối" danger onClose={onClose}
      description="Khách thấy lý do này. Đơn giữ nguyên như cũ."
      pending={reject.isPending} error={reject.error} onConfirm={(note) => reject.mutate(note)} />
  );
}

/** Staff take the increase of a quoted change; covering it applies the change. */
function ChangePaymentDialog({ booking, modification, onClose }: { booking: BookingDetail; modification: Modification; onClose: () => void }) {
  const store = useQuery({ queryKey: ['store-info'], queryFn: storeApi.info, staleTime: 5 * 60_000 });
  const methods = useMemo(() => (store.data?.payment_methods ?? []).filter((m) => m !== 'GATEWAY'), [store.data]);
  const [method, setMethod] = useState<PaymentMethod>('CASH');
  const [rent, setRent] = useState(String(modification.due_rent.amount));
  const [security, setSecurity] = useState(String(modification.due_security.amount));
  // Stays the same while this dialog is open, so double submits count once.
  const idempotencyKey = useRef(crypto.randomUUID());
  const portions = [
    { bucket: 'RENTAL' as const, value: Number(rent) },
    { bucket: 'SECURITY' as const, value: Number(security) },
  ].filter((p) => p.value > 0).map((p) => ({ bucket: p.bucket, amount: { amount: p.value, currency: 'VND' as const } }));
  const record = useAction(() => bookingApi.recordPayment(booking.id, {
    idempotency_key: idempotencyKey.current, method, portions, modification_ref: modification.id,
  }), { inline: true, success: 'Đã ghi nhận thu phần chênh.', invalidate, onSuccess: onClose });
  return (
    <Modal open title="Thu phần chênh của thay đổi" onClose={onClose}>
      <div className="stack">
        <p className="small muted">Thu đủ phần tăng thì thay đổi được áp dụng ngay trong cùng lần ghi nhận.</p>
        <Field label="Hình thức" required>
          <Select value={method} onChange={(e) => setMethod(e.target.value as PaymentMethod)}>
            {methods.map((m) => <option key={m} value={m}>{paymentMethod[m]}</option>)}
          </Select>
        </Field>
        <Field label="Tiền thuê tăng thêm (VND)" hint={`Còn phải thu ${formatMoney(modification.due_rent)}`}>
          <Input type="number" inputMode="numeric" min={0} step={1} value={rent} onChange={(e) => setRent(e.target.value)} />
        </Field>
        <Field label="Tiền bảo đảm tăng thêm (VND)" hint={`Còn phải thu ${formatMoney(modification.due_security)}`}>
          <Input type="number" inputMode="numeric" min={0} step={1} value={security} onChange={(e) => setSecurity(e.target.value)} />
        </Field>
        {method === 'BANK_TRANSFER' && <Notice tone="info">Chỉ ghi nhận sau khi đã thấy tiền về tài khoản.</Notice>}
        <FormError error={record.error} />
        <div className="modal-actions">
          <Button variant="ghost" onClick={onClose}>Quay lại</Button>
          <Button disabled={portions.length === 0} loading={record.isPending} onClick={() => record.mutate(undefined)}>Ghi nhận</Button>
        </div>
      </div>
    </Modal>
  );
}

interface LinePick {
  offeringId: string;
  slug: string;
  variantId: string;
  selections: Record<string, string>;
}

function pickOf(l: BookingLine): LinePick {
  return { offeringId: l.offering_id, slug: l.slug, variantId: l.choice.variant_id, selections: { ...l.choice.selections } };
}

function changed(l: BookingLine, p: LinePick): boolean {
  if (p.offeringId !== l.offering_id || p.variantId !== l.choice.variant_id) return true;
  const keys = new Set([...Object.keys(p.selections), ...Object.keys(l.choice.selections)]);
  return [...keys].some((k) => p.selections[k] !== l.choice.selections[k]);
}

function sizeLabel(v: { size: string; color: string; sku: string }): string {
  return [v.size, v.color].filter(Boolean).join(' · ') || v.sku;
}

/** One line of the booking: another size, other bundle options or another bundle. */
function LineEditor({ line, pick, onChange, bundles }: {
  line: BookingLine; pick: LinePick; onChange: (p: LinePick) => void; bundles: { id: string; slug: string; name: string }[];
}) {
  const offering = useQuery({
    queryKey: ['offering', line.kind, pick.slug],
    queryFn: () => catalogApi.offering(line.kind, pick.slug),
    enabled: pick.slug !== '',
  });
  // Another bundle starts with the first option of each component.
  const detail = offering.data;
  useEffect(() => {
    if (detail && detail.id === pick.offeringId && line.kind === 'BUNDLE' && Object.keys(pick.selections).length === 0 && detail.components.length > 0) {
      onChange({ ...pick, selections: Object.fromEntries(detail.components.map((c) => [c.key, c.options[0]?.id ?? ''])) });
    }
  }, [detail, pick, line.kind, onChange]);
  return (
    <fieldset className="stack-sm" style={{ border: 0, padding: 0, margin: 0 }}>
      <legend className="field-label">{line.name} <span className="small muted">(hiện tại: {line.selection})</span></legend>
      {line.kind === 'BUNDLE' && bundles.length > 0 && (
        <Field label="Bộ trang phục">
          <Select value={pick.slug} onChange={(e) => {
            const b = bundles.find((x) => x.slug === e.target.value);
            if (b) onChange(b.id === line.offering_id ? pickOf(line) : { offeringId: b.id, slug: b.slug, variantId: '', selections: {} });
          }}>
            {bundles.map((b) => <option key={b.id} value={b.slug}>{b.name}</option>)}
          </Select>
        </Field>
      )}
      <QueryState query={offering} skeleton={<Skeleton height={40} />}>
        {(o) => {
          if (o.id !== pick.offeringId) return null;
          if (line.kind === 'ITEM') {
            return (
              <Field label="Size">
                <Select value={pick.variantId} onChange={(e) => onChange({ ...pick, variantId: e.target.value })}>
                  {o.variants.map((v) => <option key={v.id} value={v.id}>{sizeLabel(v)}</option>)}
                </Select>
              </Field>
            );
          }
          return (
            <div className="form-grid">
              {o.components.filter((c) => c.options.length > 1 || o.id !== line.offering_id).map((c) => (
                <Field key={c.key} label={c.item_name}>
                  <Select value={pick.selections[c.key] ?? ''} onChange={(e) => onChange({ ...pick, selections: { ...pick.selections, [c.key]: e.target.value } })}>
                    {c.options.map((v) => <option key={v.id} value={v.id}>{sizeLabel(v)}</option>)}
                  </Select>
                </Field>
              ))}
            </div>
          );
        }}
      </QueryState>
    </fieldset>
  );
}

/**
 * Asks for a change. `extend` offers only a package (after handover only an
 * extension is possible); `modify` also lets each line change. Customers try
 * to price the change at once; when the backend says they may not (window,
 * allowance, stock) they can still send it to the store.
 */
export function ChangeDialog({ booking, mode, staff, onClose }: { booking: BookingDetail; mode: 'modify' | 'extend'; staff: boolean; onClose: () => void }) {
  const packages = useQuery({ queryKey: ['catalog', 'packages'], queryFn: catalogApi.packages, staleTime: 5 * 60_000 });
  const hasBundle = booking.lines.some((l) => l.kind === 'BUNDLE');
  const bundles = useQuery({
    queryKey: ['catalog', 'offerings', 'BUNDLE'],
    queryFn: () => catalogApi.offerings({ kind: 'BUNDLE', page_size: 100 }),
    enabled: mode === 'modify' && hasBundle, staleTime: 5 * 60_000,
  });
  const [picks, setPicks] = useState<Record<string, LinePick>>(() => Object.fromEntries(booking.lines.map((l) => [l.id, pickOf(l)])));
  const setPick = useCallback((lineId: string) => (p: LinePick) => setPicks((all) => ({ ...all, [lineId]: p })), []);
  const [packageId, setPackageId] = useState('');
  const [reason, setReason] = useState('');
  const [storeFault, setStoreFault] = useState(false);

  const pickFor = (l: BookingLine): LinePick => picks[l.id] ?? pickOf(l);
  const changes: LineChangeInput[] = mode === 'extend' ? [] : booking.lines.filter((l) => changed(l, pickFor(l))).map((l) => {
    const p = pickFor(l);
    return l.kind === 'ITEM'
      ? { line_id: l.id, kind: l.kind, offering_id: p.offeringId, variant_id: p.variantId }
      : { line_id: l.id, kind: l.kind, offering_id: p.offeringId, selections: p.selections };
  });
  const body = (quote: boolean) => ({
    changes, package_id: packageId || undefined, reason: reason.trim(), quote, ...(staff ? { store_fault: storeFault } : {}),
  });
  const submit = useAction((quote: boolean) => modificationApi.request(booking.id, body(quote)), {
    inline: true, invalidate, onSuccess: onClose,
    success: (m) => (m.status === 'REQUESTED' ? 'Đã gửi yêu cầu cho cửa hàng.' : 'Đã báo giá và giữ hàng cho thay đổi.'),
  });
  const offerStore = !staff && submit.error instanceof ApiError && sendableToStore.includes(submit.error.code);
  const ready = mode === 'extend' ? packageId !== '' : changes.length > 0 || packageId !== '';

  return (
    <Modal open wide title={mode === 'extend' ? 'Gia hạn thuê' : 'Đổi size, bộ hoặc gói thuê'} onClose={onClose}>
      <div className="stack">
        <p className="small muted">
          {mode === 'extend'
            ? 'Chọn gói dài hơn; giờ nhận giữ nguyên, hạn trả lùi theo gói. Cửa hàng kiểm tra lịch hàng và báo giá phần thuê thêm.'
            : 'Món không đổi giữ nguyên giá đã đặt; món đổi tính theo giá hiện tại. Không thu phí đổi size. Đổi gói áp dụng cho cả đơn, giờ nhận giữ nguyên.'}
        </p>
        <Field label={mode === 'extend' ? 'Gói mới' : 'Gói thuê'} required={mode === 'extend'}>
          <QueryState query={packages} skeleton={<Skeleton height={40} />}>
            {(list) => (
              <Select value={packageId} onChange={(e) => setPackageId(e.target.value)}>
                <option value="">{mode === 'extend' ? 'Chọn gói' : `Giữ gói hiện tại (${booking.package_label})`}</option>
                {list.filter((p) => p.label !== booking.package_label).map((p) => <option key={p.id} value={p.id}>{p.label}</option>)}
              </Select>
            )}
          </QueryState>
        </Field>
        {mode === 'modify' && booking.lines.map((l) => (
          <LineEditor key={l.id} line={l} pick={pickFor(l)} onChange={setPick(l.id)}
            bundles={l.kind === 'BUNDLE' ? (bundles.data?.items ?? []) : []} />
        ))}
        <Field label="Ghi chú cho cửa hàng"><Textarea value={reason} maxLength={500} onChange={(e) => setReason(e.target.value)} /></Field>
        {staff && mode === 'modify' && (
          <Checkbox label="Lỗi do cửa hàng (không làm tăng tiền thuê và tiền bảo đảm của món đổi)" checked={storeFault} onChange={(e) => setStoreFault(e.target.checked)} />
        )}
        <FormError error={submit.error} />
        {offerStore && <Notice tone="info">Bạn có thể gửi yêu cầu này để cửa hàng kiểm tra và báo giá. Đơn giữ nguyên cho đến khi thay đổi được áp dụng.</Notice>}
        <div className="modal-actions">
          <Button variant="ghost" onClick={onClose}>Quay lại</Button>
          {offerStore && <Button variant="outline" loading={submit.isPending} onClick={() => submit.mutate(false)}>Gửi yêu cầu cho cửa hàng</Button>}
          {!offerStore && (
            <Button disabled={!ready} loading={submit.isPending} onClick={() => submit.mutate(!(mode === 'extend' && !staff))}>
              {mode === 'extend' && !staff ? 'Gửi yêu cầu gia hạn' : 'Xem báo giá và giữ hàng'}
            </Button>
          )}
        </div>
      </div>
    </Modal>
  );
}

/** Earlier changes of a booking, newest first. */
export function ModificationHistory({ bookingId }: { bookingId: string }) {
  const history = useQuery({ queryKey: ['modifications', bookingId], queryFn: () => modificationApi.history(bookingId, { page: 1, page_size: 20 }) });
  return (
    <QueryState query={history} skeleton={<Skeleton height={60} />}>
      {(page) => {
        const done = page.items.filter((m) => !['REQUESTED', 'QUOTED', 'AWAITING_PAYMENT'].includes(m.status));
        if (done.length === 0) return <p className="small muted">Chưa có thay đổi nào.</p>;
        return (
          <ul className="stack-sm small">
            {done.map((m) => (
              <li key={m.id} className="row between">
                <span>
                  {m.kinds.map((k) => changeKind[k]).join(', ')}
                  <span className="cell-sub">{formatDateTime(m.decided_at ?? m.created_at)} · {m.requested_by}</span>
                  {m.decision_note && <span className="cell-sub multiline">{m.decision_note}</span>}
                </span>
                <StatusBadge status={modificationStatus[m.status]} />
              </li>
            ))}
          </ul>
        );
      }}
    </QueryState>
  );
}
