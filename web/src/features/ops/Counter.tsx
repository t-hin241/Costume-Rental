import { useQuery } from '@tanstack/react-query';
import { useState, type FormEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { QueryError, useAction } from '../../components/feedback';
import { Button, Card, Checkbox, Field, FormError, Input, Notice, PageHeader, Select, Skeleton } from '../../components/ui';
import { catalogApi, opsApi, storeApi } from '../../lib/api/endpoints';
import type { BookingLineInput, CounterBookingInput, CounterCustomer, OfferingDetail } from '../../lib/api/types';
import { businessToday } from '../../lib/format';
import { useRequestKey } from '../../lib/hooks';
import { QuoteBreakdown, usePackages } from '../shop/shared';

interface CounterLine extends BookingLineInput {
  label: string;
}

/**
 * Decision D54: staff place a booking for a walk-in customer. The customer
 * is found by email or phone, or gets a new account (activated later from
 * an email). Today's counter slot under way can still be booked; every
 * other rule is the backend's, as for an online booking.
 */
export default function Counter() {
  const [customer, setCustomer] = useState<CounterCustomer | null>(null);
  return (
    <>
      <PageHeader title="Đặt tại quầy" subtitle="Đặt đơn hộ khách đến cửa hàng. Đơn thuộc tài khoản của khách; giá, lịch và tồn kho kiểm tra như đặt online." />
      <div className="stack">
        {customer
          ? (
            <Card title="Khách" actions={<Button variant="ghost" size="sm" onClick={() => setCustomer(null)}>Đổi khách</Button>}>
              <p><strong>{customer.full_name || customer.email}</strong> <span className="muted">· {customer.email} · {customer.phone}</span></p>
            </Card>
          )
          : <CustomerStep onPick={setCustomer} />}
        {customer && <BookingStep customer={customer} />}
      </div>
    </>
  );
}

function CustomerStep({ onPick }: { onPick: (c: CounterCustomer) => void }) {
  const [term, setTerm] = useState('');
  const [query, setQuery] = useState<{ email?: string; phone?: string } | null>(null);
  const found = useQuery({ queryKey: ['ops', 'customers', query], queryFn: () => opsApi.findCustomers(query!), enabled: query !== null });
  const [draft, setDraft] = useState({ email: '', full_name: '', phone: '' });
  const create = useAction(() => opsApi.createCustomer({ ...draft, email: draft.email.trim() }), {
    inline: true, success: 'Đã tạo tài khoản. Khách nhận email để đặt mật khẩu.', onSuccess: onPick,
  });
  const search = (e: FormEvent) => {
    e.preventDefault();
    const t = term.trim();
    setQuery(t.includes('@') ? { email: t } : { phone: t });
  };
  return (
    <>
      <Card title="Tìm khách">
        <form className="stack" onSubmit={search}>
          <Field label="Email hoặc số điện thoại" hint="Nhập đúng toàn bộ email hoặc số điện thoại.">
            <Input value={term} required maxLength={254} onChange={(e) => setTerm(e.target.value)} />
          </Field>
          <div><Button type="submit" variant="outline" disabled={!term.trim()}>Tìm</Button></div>
        </form>
        {found.error && <QueryError error={found.error} />}
        {found.data && (found.data.items.length === 0
          ? <p className="small muted" style={{ marginTop: 12 }}>Không có khách nào khớp. Tạo tài khoản mới bên dưới.</p>
          : (
            <ul className="stack" style={{ marginTop: 12 }}>
              {found.data.items.map((c) => (
                <li key={c.id} className="row" style={{ justifyContent: 'space-between' }}>
                  <span><strong>{c.full_name || c.email}</strong> <span className="muted">· {c.email} · {c.phone}</span></span>
                  <Button size="sm" onClick={() => onPick(c)}>Chọn</Button>
                </li>
              ))}
            </ul>
          ))}
      </Card>
      <Card title="Khách mới">
        <form className="stack" onSubmit={(e) => { e.preventDefault(); create.mutate(undefined); }}>
          <p className="small muted">Bắt buộc có email. Tài khoản chưa có mật khẩu; khách nhận email để đặt mật khẩu và xem đơn.</p>
          <div className="form-grid">
            <Field label="Email" required><Input type="email" value={draft.email} required maxLength={254} onChange={(e) => setDraft({ ...draft, email: e.target.value })} /></Field>
            <Field label="Họ tên" required><Input value={draft.full_name} required maxLength={120} onChange={(e) => setDraft({ ...draft, full_name: e.target.value })} /></Field>
            <Field label="Số điện thoại" required><Input type="tel" value={draft.phone} required maxLength={20} onChange={(e) => setDraft({ ...draft, phone: e.target.value })} /></Field>
          </div>
          <FormError error={create.error} />
          <div><Button type="submit" loading={create.isPending} disabled={!draft.email.trim() || !draft.full_name.trim() || !draft.phone.trim()}>Tạo tài khoản</Button></div>
        </form>
      </Card>
    </>
  );
}

function BookingStep({ customer }: { customer: CounterCustomer }) {
  const navigate = useNavigate();
  const packages = usePackages();
  const terms = useQuery({ queryKey: ['rental-terms'], queryFn: storeApi.terms });
  const [packageId, setPackageId] = useState('');
  const [date, setDate] = useState(businessToday());
  const [slotId, setSlotId] = useState('');
  const [lines, setLines] = useState<CounterLine[]>([]);
  const [coupon, setCoupon] = useState('');
  const [agreed, setAgreed] = useState(false);
  const calendar = useQuery({ queryKey: ['ops', 'counter-calendar', date], queryFn: () => opsApi.counterCalendar(date, date), enabled: Boolean(date) });
  const day = calendar.data?.days[0];
  const termsVersion = terms.data?.terms?.version;
  const requestKey = useRequestKey();

  const input: CounterBookingInput | null = packageId && slotId && lines.length > 0 ? {
    customer_id: customer.id, package_id: packageId, pickup_date: date, slot_id: slotId, outbound: 'STORE', return: 'STORE',
    lines: lines.map(({ label: _label, ...l }) => l),
    ...(coupon.trim() ? { coupon_code: coupon.trim() } : {}),
  } : null;
  const quote = useQuery({ queryKey: ['ops', 'counter-quote', input], queryFn: () => opsApi.counterQuote(input!), enabled: input !== null, retry: false });
  const place = useAction(() => opsApi.placeCounterBooking({
    ...input!, request_key: requestKey(input), ...(termsVersion ? { accepted_terms: termsVersion } : {}),
  }), { inline: true, success: (b) => `Đã tạo đơn ${b.code}. Ghi nhận tiền trên trang đơn.`, onSuccess: (b) => navigate(`/ops/bookings/${b.id}`) });

  return (
    <>
      <Card title="Lịch thuê">
        <div className="stack">
          <Field label="Gói thuê" required>
            <Select value={packageId} required onChange={(e) => setPackageId(e.target.value)}>
              <option value="">Chọn gói</option>
              {(packages.data ?? []).map((p) => <option key={p.id} value={p.id}>{p.label}</option>)}
            </Select>
          </Field>
          <div className="form-grid">
            <Field label="Ngày nhận" required hint="Mặc định hôm nay; slot đang diễn ra vẫn đặt được.">
              <Input type="date" min={businessToday()} value={date} required onChange={(e) => { setDate(e.target.value); setSlotId(''); }} />
            </Field>
            <Field label="Khung giờ nhận" required>
              <Select value={slotId} required onChange={(e) => setSlotId(e.target.value)} disabled={!day?.open}>
                <option value="">{day && !day.open ? (day.reason ?? 'Không nhận hàng') : 'Chọn khung giờ'}</option>
                {(day?.slots ?? []).map((s) => <option key={s.id} value={s.id}>{s.label}</option>)}
              </Select>
            </Field>
          </div>
          {calendar.error && <QueryError error={calendar.error} />}
        </div>
      </Card>

      <Card title="Trang phục">
        <div className="stack">
          {lines.length > 0 && (
            <ul className="stack">
              {lines.map((l, i) => (
                <li key={i} className="row" style={{ justifyContent: 'space-between' }}>
                  <span>{l.label} × {l.quantity}</span>
                  <Button variant="ghost" size="sm" onClick={() => setLines(lines.filter((_, j) => j !== i))}>Bỏ</Button>
                </li>
              ))}
            </ul>
          )}
          <LinePicker onAdd={(l) => setLines([...lines, l])} />
          <Field label="Mã giảm giá"><Input value={coupon} maxLength={64} onChange={(e) => setCoupon(e.target.value)} /></Field>
        </div>
      </Card>

      <Card title="Chi phí">
        <div className="stack">
          {!input && <Notice tone="brand">Chọn gói, khung giờ và ít nhất một trang phục để xem chi phí.</Notice>}
          {input && quote.isPending && <Skeleton height={200} />}
          {quote.data && <QuoteBreakdown quote={quote.data} />}
          {quote.error && <QueryError error={quote.error} />}
          {termsVersion && (
            <Checkbox label={`Khách đã đọc và đồng ý điều khoản thuê (bản ${termsVersion})`} checked={agreed} onChange={(e) => setAgreed(e.target.checked)} />
          )}
          <FormError error={place.error} />
          <div>
            <Button loading={place.isPending} disabled={!input || !quote.data || (Boolean(termsVersion) && !agreed)} onClick={() => place.mutate(undefined)}>
              Tạo đơn cho khách
            </Button>
          </div>
        </div>
      </Card>
    </>
  );
}

/** Picks one offering, its size (or a size per bundle component) and a quantity. */
function LinePicker({ onAdd }: { onAdd: (l: CounterLine) => void }) {
  const [term, setTerm] = useState('');
  const [q, setQ] = useState('');
  const results = useQuery({ queryKey: ['ops', 'counter-offerings', q], queryFn: () => catalogApi.offerings({ q, page_size: 10 }), enabled: q !== '' });
  const [picked, setPicked] = useState<{ kind: string; slug: string } | null>(null);
  const offering = useQuery({ queryKey: ['offering', picked?.kind, picked?.slug], queryFn: () => catalogApi.offering(picked!.kind, picked!.slug), enabled: picked !== null });
  return (
    <div className="stack">
      <form className="row" onSubmit={(e) => { e.preventDefault(); setQ(term.trim()); setPicked(null); }}>
        <Input aria-label="Tìm trang phục" placeholder="Tìm trang phục theo tên" value={term} maxLength={100} onChange={(e) => setTerm(e.target.value)} />
        <Button type="submit" variant="outline" disabled={!term.trim()}>Tìm</Button>
      </form>
      {results.data && !picked && (
        results.data.items.length === 0
          ? <p className="small muted">Không tìm thấy trang phục.</p>
          : (
            <ul className="stack">
              {results.data.items.map((o) => (
                <li key={o.id} className="row" style={{ justifyContent: 'space-between' }}>
                  <span>{o.name}{o.kind === 'BUNDLE' ? ' (bộ)' : ''}</span>
                  <Button size="sm" variant="outline" onClick={() => setPicked({ kind: o.kind, slug: o.slug })}>Chọn</Button>
                </li>
              ))}
            </ul>
          )
      )}
      {picked && offering.data && <SizePicker key={offering.data.id} offering={offering.data} onCancel={() => setPicked(null)} onAdd={(l) => { onAdd(l); setPicked(null); }} />}
    </div>
  );
}

function SizePicker({ offering, onAdd, onCancel }: { offering: OfferingDetail; onAdd: (l: CounterLine) => void; onCancel: () => void }) {
  const isBundle = offering.kind === 'BUNDLE';
  const [variantId, setVariantId] = useState('');
  const [picks, setPicks] = useState<Record<string, string>>(() =>
    Object.fromEntries(offering.components.flatMap((c) => (c.options.length === 1 && c.options[0] ? [[c.key, c.options[0].id]] : []))));
  const [quantity, setQuantity] = useState(1);
  const complete = isBundle ? offering.components.every((c) => picks[c.key]) : Boolean(variantId);
  const size = (id: string | undefined, options: { id: string; size: string }[]) => options.find((o) => o.id === id)?.size ?? '';
  const label = isBundle
    ? `${offering.name} (${offering.components.map((c) => `${c.item_name} ${size(picks[c.key], c.options)}`).join(', ')})`
    : `${offering.name} (${size(variantId, offering.variants)})`;
  return (
    <div className="stack">
      <p><strong>{offering.name}</strong></p>
      <div className="form-grid">
        {isBundle
          ? offering.components.map((c) => (
            <Field key={c.key} label={c.item_name} required>
              <Select value={picks[c.key] ?? ''} required onChange={(e) => setPicks({ ...picks, [c.key]: e.target.value })}>
                <option value="">Chọn size</option>
                {c.options.filter((v) => v.status === 'ACTIVE').map((v) => <option key={v.id} value={v.id}>{v.size}{v.color ? ` · ${v.color}` : ''}</option>)}
              </Select>
            </Field>
          ))
          : (
            <Field label="Size" required>
              <Select value={variantId} required onChange={(e) => setVariantId(e.target.value)}>
                <option value="">Chọn size</option>
                {offering.variants.filter((v) => v.status === 'ACTIVE').map((v) => <option key={v.id} value={v.id}>{v.size}{v.color ? ` · ${v.color}` : ''}</option>)}
              </Select>
            </Field>
          )}
        <Field label="Số lượng" required>
          <Input type="number" min={1} max={5} value={quantity} required onChange={(e) => setQuantity(Number(e.target.value))} />
        </Field>
      </div>
      <div className="row">
        <Button variant="ghost" onClick={onCancel}>Hủy</Button>
        <Button disabled={!complete || quantity < 1} onClick={() => onAdd({
          kind: offering.kind, offering_id: offering.id, quantity, label,
          ...(isBundle ? { selections: picks } : { variant_id: variantId }),
        })}>Thêm vào đơn</Button>
      </div>
    </div>
  );
}
