import { useQuery } from '@tanstack/react-query';
import { useState, type FormEvent } from 'react';
import { Modal, ReasonDialog, useAction } from '../../components/feedback';
import { Button, Field, FormError, StatusBadge, Textarea } from '../../components/ui';
import { bookingApi, storeApi } from '../../lib/api/endpoints';
import type { BookingDetail, ContactNote, ContactOutcome } from '../../lib/api/types';
import { formatDateTime } from '../../lib/format';
import { contactOutcome } from '../../lib/labels';
import { StoreCalendarPicker } from '../shop/shared';

const invalidate = [['bookings'], ['ops']];

/**
 * Moves the booking to another day with the same package. Staff give a
 * reason; the backend decides whether the move is allowed at all.
 */
export function RescheduleDialog({ booking, staff, onClose }: { booking: BookingDetail; staff?: boolean; onClose: () => void }) {
  const [date, setDate] = useState<string>();
  const [slot, setSlot] = useState<string>();
  const [reason, setReason] = useState('');
  const calendar = useQuery({
    queryKey: ['store-calendar', 'day', date],
    queryFn: () => storeApi.calendar(date as string, date as string),
    enabled: Boolean(date),
  });
  const slots = calendar.data?.days[0]?.slots ?? [];
  const change = useAction(() => bookingApi.reschedule(booking.id, date as string, slot as string, staff ? reason.trim() : undefined), {
    inline: true, success: 'Đã đổi lịch thuê.', invalidate, onSuccess: onClose,
  });
  const ready = Boolean(date && slot) && (!staff || reason.trim() !== '');
  return (
    <Modal open title="Đổi lịch thuê" onClose={onClose}>
      <div className="stack">
        {staff
          ? <p className="small muted">Giữ nguyên gói thuê, không tính phí. Khách nhận email báo lịch mới. Đơn đang chuẩn bị sẽ quay về đã xác nhận để chuẩn bị lại. Nếu lịch mới không còn hàng, đơn giữ nguyên lịch cũ.</p>
          : <p className="small muted">Giữ nguyên gói thuê. Nếu lịch mới không còn hàng, đơn giữ nguyên lịch cũ. Phí hủy vẫn tính theo ngày nhận sớm nhất của đơn, nên dời lịch không làm giảm phí.</p>}
        <StoreCalendarPicker value={date} onChange={(d) => { setDate(d); setSlot(undefined); }} />
        {date && (
          <div className="chip-group" role="radiogroup" aria-label="Khung giờ nhận">
            {slots.map((s) => <button key={s.id} type="button" role="radio" className="chip" aria-checked={slot === s.id} onClick={() => setSlot(s.id)}>{s.label}</button>)}
          </div>
        )}
        {staff && (
          <Field label="Lý do" required hint="Lý do được lưu vào lịch sử đơn.">
            <Textarea value={reason} maxLength={500} onChange={(e) => setReason(e.target.value)} />
          </Field>
        )}
        <FormError error={change.error} />
        <div className="modal-actions">
          <Button variant="ghost" onClick={onClose}>Quay lại</Button>
          <Button disabled={!ready} loading={change.isPending} onClick={() => change.mutate(undefined)}>Đổi lịch</Button>
        </div>
      </div>
    </Modal>
  );
}

/** Swaps one allocated asset for another ready one of the same size. */
export function ReplaceAssetDialog({ bookingId, allocationId, label, onClose }: {
  bookingId: string; allocationId: string; label: string; onClose: () => void;
}) {
  const replace = useAction((reason: string) => bookingApi.replaceAsset(bookingId, allocationId, reason), {
    inline: true, success: 'Đã đổi sang tài sản khác cùng size.', invalidate, onSuccess: onClose,
  });
  return (
    <ReasonDialog
      open
      title={`Đổi tài sản: ${label}`}
      description={<p className="small muted">Hệ thống chọn một tài sản khác cùng size đang sẵn sàng cho lịch của đơn; tài sản cũ được trả lại kho ngay. Nếu không còn tài sản cùng size, hãy sửa đơn (đổi size, lỗi do cửa hàng), đổi lịch hoặc hủy đơn.</p>}
      confirmLabel="Đổi tài sản"
      pending={replace.isPending}
      error={replace.error}
      onClose={onClose}
      onConfirm={(reason) => replace.mutate(reason)}
    />
  );
}

/** Records reaching, or trying to reach, the customer. */
export function ContactNoteDialog({ bookingId, onClose }: { bookingId: string; onClose: () => void }) {
  const [outcome, setOutcome] = useState<ContactOutcome>();
  const [note, setNote] = useState('');
  const save = useAction(() => bookingApi.noteContact(bookingId, outcome as ContactOutcome, note.trim()), {
    inline: true, success: 'Đã ghi liên hệ khách.', invalidate, onSuccess: onClose,
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate(undefined);
  };
  return (
    <Modal open title="Ghi liên hệ khách" onClose={onClose}>
      <form className="stack" onSubmit={submit}>
        <p className="small muted">Chỉ nhân viên thấy ghi chú này. Ghi chú không đổi trạng thái đơn.</p>
        <div className="chip-group" role="radiogroup" aria-label="Kết quả liên hệ">
          {(Object.keys(contactOutcome) as ContactOutcome[]).map((o) => (
            <button key={o} type="button" role="radio" className="chip" aria-checked={outcome === o} onClick={() => setOutcome(o)}>{contactOutcome[o].label}</button>
          ))}
        </div>
        <Field label="Ghi chú" hint="Ví dụ: khách hẹn trả lúc 18h.">
          <Textarea value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} />
        </Field>
        <FormError error={save.error} />
        <div className="modal-actions">
          <Button variant="ghost" onClick={onClose}>Quay lại</Button>
          <Button type="submit" loading={save.isPending} disabled={!outcome}>Lưu</Button>
        </div>
      </form>
    </Modal>
  );
}

/** One contact note: outcome, who, when and the note. */
export function ContactLine({ note }: { note: ContactNote }) {
  return (
    <div className="stack-sm">
      <div className="row" style={{ gap: 6 }}>
        <StatusBadge status={contactOutcome[note.outcome]} />
        <span className="small muted">{note.actor} · {formatDateTime(note.at)}</span>
      </div>
      {note.note && <span className="small multiline">{note.note}</span>}
    </div>
  );
}

export function ContactNotes({ notes }: { notes: ContactNote[] }) {
  if (notes.length === 0) return <p className="small muted">Chưa ghi lần liên hệ nào.</p>;
  return <div className="stack">{notes.map((n) => <ContactLine key={n.id} note={n} />)}</div>;
}
