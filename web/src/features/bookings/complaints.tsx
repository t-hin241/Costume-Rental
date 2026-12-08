import { useState, type ChangeEvent, type FormEvent } from 'react';
import { Modal, ReasonDialog, useAction } from '../../components/feedback';
import { Button, Checkbox, Field, FormError, Input, Notice, Select, StatusBadge, Textarea } from '../../components/ui';
import { complaintApi } from '../../lib/api/endpoints';
import type { BookingDetail, Complaint, ComplaintKind, DeliveryFault } from '../../lib/api/types';
import { formatDateTime, formatMoney } from '../../lib/format';
import { complaintKind, complaintStatus, deliveryFault, deliveryStatus } from '../../lib/labels';
import { CourierWindowPicker, legLabel } from './delivery';

// Delivery complaints (decision D20, T04): the customer, or staff for them,
// reports a problem within the window after the courier delivered; staff
// accept or reject, then replace (free courier) or refund. The server decides
// every action and amount.

const invalidate = [['bookings'], ['deliveries'], ['complaints']];

/** Mirrors the server limit (T04): five photos per complaint. */
export const maxPhotos = 5;

/** Reports a problem with the delivered parcel, with photos for wrong or damaged items. */
export function ComplaintDialog({ booking, onClose }: { booking: BookingDetail; onClose: () => void }) {
  const [kind, setKind] = useState<ComplaintKind>();
  const [assets, setAssets] = useState<string[]>([]);
  const [description, setDescription] = useState('');
  const [photos, setPhotos] = useState<{ name: string; url: string }[]>([]);
  const upload = useAction((file: File) => complaintApi.uploadEvidence(file), {
    inline: true, onSuccess: (p) => setPhotos((list) => [...list, p]),
  });
  const raise = useAction(() => complaintApi.raise(booking.id, { kind: kind as ComplaintKind, asset_ids: assets, description: description.trim(), evidence: photos.map((p) => p.name) }), {
    inline: true, success: 'Đã gửi báo sự cố cho cửa hàng.', invalidate, onSuccess: onClose,
  });
  const out = booking.items.filter((i) => i.state === 'WITH_CUSTOMER');
  const needsPhoto = kind === 'WRONG_ITEM' || kind === 'DAMAGED_ON_ARRIVAL';
  const ready = kind && assets.length > 0 && description.trim() && (!needsPhoto || photos.length > 0);
  const pick = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (file && photos.length < maxPhotos) upload.mutate(file);
  };
  const submit = (e: FormEvent) => { e.preventDefault(); raise.mutate(undefined); };
  return (
    <Modal open title="Báo sự cố khi nhận hàng" onClose={onClose} wide>
      <form className="stack" onSubmit={submit}>
        <p className="small muted">Báo trong thời gian cửa hàng quy định sau khi hãng giao. Cửa hàng xác minh rồi giao bù miễn phí hoặc hoàn phần tiền thuê của món bị ảnh hưởng.</p>
        <div className="chip-group" role="radiogroup" aria-label="Loại sự cố">
          {(Object.keys(complaintKind) as ComplaintKind[]).map((k) => (
            <button key={k} type="button" role="radio" className="chip" aria-checked={kind === k} onClick={() => setKind(k)}>{complaintKind[k]}</button>
          ))}
        </div>
        <Field label="Món bị ảnh hưởng" required>
          <div className="stack-sm">
            {out.map((i) => (
              <Checkbox key={i.asset_id} label={`${i.name} ${i.variant_label}`} checked={assets.includes(i.asset_id)}
                onChange={(e) => setAssets((list) => e.target.checked ? [...list, i.asset_id] : list.filter((a) => a !== i.asset_id))} />
            ))}
          </div>
        </Field>
        <Field label="Mô tả" required>
          <Textarea value={description} maxLength={1000} onChange={(e) => setDescription(e.target.value)} />
        </Field>
        <Field label={`Ảnh (${photos.length}/${maxPhotos})`} required={needsPhoto} hint="Sai món hoặc hỏng cần ít nhất một ảnh. Chỉ bạn và cửa hàng xem được ảnh.">
          <div className="stack-sm">
            {photos.length > 0 && (
              <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
                {photos.map((p) => <img key={p.name} src={p.url} alt="Ảnh đính kèm" width={72} height={72} style={{ objectFit: 'cover' }} />)}
              </div>
            )}
            {photos.length < maxPhotos && (
              <input type="file" accept="image/jpeg,image/png,image/webp" aria-label="Thêm ảnh" disabled={upload.isPending} onChange={pick} />
            )}
          </div>
        </Field>
        <FormError error={upload.error ?? raise.error} />
        <div className="modal-actions">
          <Button variant="ghost" onClick={onClose}>Quay lại</Button>
          <Button type="submit" disabled={!ready} loading={raise.isPending}>Gửi báo sự cố</Button>
        </div>
      </form>
    </Modal>
  );
}

type Decision = { kind: 'accept' | 'reject' | 'replace' | 'refund'; complaint: Complaint } | null;

/** The booking's complaints; staff get the decisions the server offers. */
export function ComplaintList({ complaints }: { complaints: Complaint[] }) {
  const [decision, setDecision] = useState<Decision>(null);
  const close = () => setDecision(null);
  return (
    <div className="stack">
      {complaints.map((c) => (
        <div key={c.id} className="stack-sm">
          <div className="row between">
            <div>
              <strong>{complaintKind[c.kind]}</strong>
              <span className="cell-sub">{c.raised_by === 'CUSTOMER' ? 'Khách báo' : 'Cửa hàng ghi thay khách'} · {formatDateTime(c.raised_at)} · {c.items.map((i) => i.asset_code).join(', ')}</span>
            </div>
            <StatusBadge status={complaintStatus[c.status]} />
          </div>
          <span className="small multiline">{c.description}</span>
          {c.evidence.length > 0 && (
            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              {c.evidence.map((url) => (
                <a key={url} href={url} target="_blank" rel="noreferrer"><img src={url} alt="Ảnh khiếu nại" width={72} height={72} style={{ objectFit: 'cover' }} /></a>
              ))}
            </div>
          )}
          {c.decision_note && <span className="small muted multiline">Cửa hàng: {c.decision_note}{c.fault ? ` (${deliveryFault[c.fault]})` : ''}</span>}
          {c.credit && <span className="small">Hoàn tiền thuê: <strong className="tnum">{formatMoney(c.credit)}</strong> (chờ duyệt chi)</span>}
          {c.shipments.map((s) => (
            <span key={s.id} className="small">{legLabel({ direction: s.direction, complaint_id: c.id })}: {deliveryStatus[s.status].label}</span>
          ))}
          {c.actions.length > 0 && (
            <div className="action-bar">
              {c.actions.includes('accept') && <Button size="sm" onClick={() => setDecision({ kind: 'accept', complaint: c })}>Chấp nhận</Button>}
              {c.actions.includes('reject') && <Button size="sm" variant="ghost" onClick={() => setDecision({ kind: 'reject', complaint: c })}>Từ chối</Button>}
              {c.actions.includes('replace') && <Button size="sm" onClick={() => setDecision({ kind: 'replace', complaint: c })}>Giao bù</Button>}
              {c.actions.includes('refund') && <Button size="sm" variant="outline" onClick={() => setDecision({ kind: 'refund', complaint: c })}>Hoàn tiền thuê</Button>}
            </div>
          )}
        </div>
      ))}
      {decision?.kind === 'accept' && <AcceptDialog complaint={decision.complaint} onClose={close} />}
      {decision?.kind === 'replace' && <ReplaceDialog complaint={decision.complaint} onClose={close} />}
      {decision?.kind === 'reject' && <NoteDecision complaint={decision.complaint} refund={false} onClose={close} />}
      {decision?.kind === 'refund' && <NoteDecision complaint={decision.complaint} refund onClose={close} />}
    </div>
  );
}

function AcceptDialog({ complaint, onClose }: { complaint: Complaint; onClose: () => void }) {
  const [fault, setFault] = useState<DeliveryFault>('STORE');
  const [note, setNote] = useState('');
  const [date, setDate] = useState<string>();
  const [windowId, setWindowId] = useState<string>();
  const collect = complaint.kind !== 'MISSING_ITEM';
  const accept = useAction(() => complaintApi.accept(complaint.id, {
    fault, note: note.trim(), ...(collect ? { collection_date: date, collection_window_id: windowId } : {}),
  }), { inline: true, success: 'Đã chấp nhận khiếu nại.', invalidate, onSuccess: onClose });
  const ready = note.trim() && (!collect || (date && windowId));
  const submit = (e: FormEvent) => { e.preventDefault(); accept.mutate(undefined); };
  return (
    <Modal open title="Chấp nhận khiếu nại" onClose={onClose} wide>
      <form className="stack" onSubmit={submit}>
        <p className="small muted">Chỉ chấp nhận khi lỗi do cửa hàng hoặc hãng; lỗi do khách thì từ chối. Món thiếu không bị tính trễ hay mất.</p>
        <Field label="Lỗi do" required>
          <Select value={fault} onChange={(e) => setFault(e.target.value as DeliveryFault)}>
            <option value="STORE">{deliveryFault.STORE}</option>
            <option value="CARRIER">{deliveryFault.CARRIER}</option>
          </Select>
        </Field>
        {collect && (
          <>
            <Notice tone="info" title="Thu hồi món lỗi">Một vận đơn lấy hàng miễn phí được tạo ngay để thu món sai hoặc hỏng. Nhập mã vận đơn ở phần giao nhận sau khi đặt với hãng.</Notice>
            <CourierWindowPicker date={date} windowId={windowId} dateLabel="Ngày thu hồi" onChange={(d, w) => { setDate(d); setWindowId(w); }} />
          </>
        )}
        <Field label="Ghi chú" required hint="Khách thấy ghi chú này."><Textarea value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} /></Field>
        <FormError error={accept.error} />
        <div className="modal-actions">
          <Button variant="ghost" onClick={onClose}>Quay lại</Button>
          <Button type="submit" disabled={!ready} loading={accept.isPending}>Chấp nhận</Button>
        </div>
      </form>
    </Modal>
  );
}

function ReplaceDialog({ complaint, onClose }: { complaint: Complaint; onClose: () => void }) {
  const [code, setCode] = useState('');
  const [note, setNote] = useState('');
  const [date, setDate] = useState<string>();
  const [windowId, setWindowId] = useState<string>();
  const replace = useAction(() => complaintApi.replace(complaint.id, {
    note: note.trim(), shipment_code: code.trim(), date: date as string, window_id: windowId as string,
  }), { inline: true, success: 'Đã giao bù cho shipper.', invalidate, onSuccess: onClose });
  const ready = code.trim() && note.trim() && date && windowId;
  const submit = (e: FormEvent) => { e.preventDefault(); replace.mutate(undefined); };
  return (
    <Modal open title="Giao bù miễn phí" onClose={onClose} wide>
      <form className="stack" onSubmit={submit}>
        <p className="small muted">Hệ thống chọn món cùng size đang sẵn sàng và ghi nhận đã giao cho shipper ngay khi xác nhận. Đặt vận đơn trên ứng dụng của hãng trước. Nếu hết hàng, hãy hoàn tiền thuê thay vì giao bù.</p>
        <Field label="Mã vận đơn" required><Input value={code} maxLength={64} onChange={(e) => setCode(e.target.value)} /></Field>
        <CourierWindowPicker date={date} windowId={windowId} dateLabel="Ngày giao bù" onChange={(d, w) => { setDate(d); setWindowId(w); }} />
        <Field label="Ghi chú" required hint="Khách thấy ghi chú này."><Textarea value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} /></Field>
        <FormError error={replace.error} />
        <div className="modal-actions">
          <Button variant="ghost" onClick={onClose}>Quay lại</Button>
          <Button type="submit" disabled={!ready} loading={replace.isPending}>Giao bù</Button>
        </div>
      </form>
    </Modal>
  );
}

function NoteDecision({ complaint, refund, onClose }: { complaint: Complaint; refund: boolean; onClose: () => void }) {
  const decide = useAction((note: string) => (refund ? complaintApi.refund(complaint.id, note) : complaintApi.reject(complaint.id, note)), {
    inline: true, success: refund ? 'Đã hoàn tiền thuê, khoản hoàn chờ duyệt.' : 'Đã từ chối khiếu nại.', invalidate, onSuccess: onClose,
  });
  return (
    <ReasonDialog
      open
      title={refund ? 'Hoàn tiền thuê của món bị ảnh hưởng' : 'Từ chối khiếu nại'}
      description={<p className="small muted">{refund
        ? 'Hoàn theo tỷ lệ giá thuê/ngày của món, làm tròn lên; mỗi món hoàn một lần. Khoản hoàn đi qua duyệt chi như các khoản hoàn khác.'
        : 'Chỉ từ chối khi lỗi do khách hoặc không xác minh được. Khách thấy lý do.'}</p>}
      confirmLabel={refund ? 'Hoàn tiền' : 'Từ chối'}
      danger={!refund}
      pending={decide.isPending}
      error={decide.error}
      onClose={onClose}
      onConfirm={(note) => decide.mutate(note)}
    />
  );
}
