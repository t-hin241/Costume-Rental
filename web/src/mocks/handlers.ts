import { http, HttpResponse, type HttpHandler } from 'msw';
import type {
  AssetAction, AssetStatus, Availability, BookingInput, BookingLineInput, ChangeKind, ModificationInput, ManualRevenueInput, Reconciliation, RevenueCategory, RevenueEntry, TaxProfile, TaxProfileInput, Transaction, TxnKind, BookingItem, BookingLine, CalendarDay, Condition, Dashboard, FeeKind, OfferingCard, Page, PaymentChannel, PaymentPurpose, PaymentSession, PublicPolicy, Quote, Role, Session, ChargeKind, ClosureRequest, ConflictAlert, ContactNote, ContactOutcome, RentalTerms, ClosedDayBooking, StoreClosure,
} from '../lib/api/types';
import { addBusinessDays, businessToday } from '../lib/format';
import {
  actionsFor, assetActions, bundleCard, bundleDeposit, bundleDetail, conditionToAsset, contactable, db, demoPassword, detailOf, financeOf, isOverdue, itemCard, itemDetail,
  itemActions, modificationView, nextCode, openModification, paymentOptions, persist, summaryOf, vnd, type MockBooking, type MockPaymentSession,
} from './db';

// A stand-in for the proposed API in web/API_CONTRACT.md, for local development
// only. Its rules imitate the contract so every screen can be walked through.

const base = '/api/v1';
const hour = 3_600_000;
const sessionKey = 'webee.mock.session';
const mfaCode = '123456';

function fail(status: number, code: string, fields?: { field: string; reason: string }[]) {
  return HttpResponse.json({ error: { code, message: code, fields }, request_id: `mock-${Math.random().toString(16).slice(2, 10)}` }, { status });
}

class Refused extends Error {
  constructor(readonly status: number, readonly code: string) { super(code); }
}

function currentUser() {
  const id = sessionStorage.getItem(sessionKey);
  return db.users.find((u) => u.id === id) ?? null;
}

function permsOf(roles: Role[]): string[] {
  return [...new Set(roles.flatMap((r) => db.matrix.matrix[r]))].sort();
}

function sessionOf(u: NonNullable<ReturnType<typeof currentUser>>): Session {
  return { status: 'authenticated', user_id: u.id, roles: u.roles, permissions: permsOf(u.roles), mfa: u.mfa_enabled, expires_at: new Date(Date.now() + 12 * hour).toISOString() };
}

function requireUser() {
  const u = currentUser();
  if (!u) throw new Refused(401, 'identity.unauthenticated');
  const perms = new Set(permsOf(u.roles));
  return { user: u, can: (p: string) => perms.has(p) };
}

function requirePerm(...anyOf: string[]) {
  const ctx = requireUser();
  if (!anyOf.some(ctx.can)) throw new Refused(403, 'identity.forbidden');
  return ctx;
}

function loadBooking(id: string | readonly string[] | undefined) {
  const b = db.bookings.find((x) => x.id === id);
  if (!b) throw new Refused(404, 'storage.not_found');
  return b;
}

function bookingAccess(id: string | readonly string[] | undefined) {
  const ctx = requireUser();
  const b = loadBooking(id);
  const own = b.customer_id === ctx.user.id;
  if (!own && !ctx.can('booking.read_all')) throw new Refused(404, 'storage.not_found');
  return { ...ctx, b, own };
}

/** Wraps a resolver: mock refusals become the API's error format, state is saved. */
function route<A extends { request: Request; params: Record<string, string | readonly string[] | undefined> }>(fn: (args: A) => Response | Promise<Response>) {
  return async (args: A) => {
    try {
      const res = await fn(args);
      persist();
      return res;
    } catch (err) {
      if (err instanceof Refused) return fail(err.status, err.code);
      throw err;
    }
  };
}

function paged<T>(rows: T[], url: URL): Page<T> {
  const page = Number(url.searchParams.get('page')) || 1;
  const size = Number(url.searchParams.get('page_size')) || 20;
  return { items: rows.slice((page - 1) * size, page * size), page, page_size: size, total: rows.length };
}

const norm = (s: string) => s.normalize('NFD').replace(/\p{M}/gu, '').replace(/đ/gi, 'd').toLowerCase();

function audit(actor: string, action: string, resource_type: string, resource_id: string, reason = '') {
  db.audit.unshift({ id: `e${Date.now()}`, occurred_at: new Date().toISOString(), actor, action, resource_type, resource_id, result: 'SUCCESS', reason, changes: {} });
}

// ---- Catalog and calendar ----

interface CardRow { card: OfferingCard; popularity: number; active: boolean }

function offerings(): CardRow[] {
  return [
    ...db.items.filter((i) => i.individually_rentable).map((i) => ({ card: itemCard(i), popularity: i.popularity, active: i.status === 'ACTIVE' })),
    ...db.bundles.map((b) => ({ card: bundleCard(b), popularity: b.popularity, active: b.status === 'ACTIVE' })),
  ].filter((r) => r.active);
}

const weekdayClosed = 1; // Monday in this demo

/** counter: staff at the counter (D54) skip the lead time and keep today's slot until it ends. */
function calendarDay(date: string, counter = false): CalendarDay {
  const today = businessToday();
  const min = counter ? today : addBusinessDays(today, Math.ceil(db.policy.booking.min_lead_hours / 24));
  const max = addBusinessDays(today, Math.floor(db.policy.booking.max_advance_hours / 24));
  const weekday = new Date(`${date}T00:00:00Z`).getUTCDay();
  if (date < min) return { date, open: false, reason: 'Cần đặt trước thời gian tối thiểu', slots: [] };
  if (date > max) return { date, open: false, reason: 'Quá xa so với thời gian được đặt trước', slots: [] };
  const closure = db.storeClosures?.find((c) => c.date === date) ?? db.recurringClosures?.find((c) => c.date === date.slice(5));
  if (closure) return { date, open: false, reason: closure.reason, slots: [] };
  if (weekday === weekdayClosed) return { date, open: false, reason: 'Cửa hàng nghỉ', slots: [] };
  const slots = [{ id: 'morning', label: '09:00 đến 12:00', end: '12:00' }, { id: 'afternoon', label: '14:00 đến 18:00', end: '18:00' }]
    .filter((s) => date > today || Date.now() < new Date(`${date}T${s.end}:00+07:00`).getTime())
    .map(({ id, label }) => ({ id, label }));
  return slots.length ? { date, open: true, reason: null, slots } : { date, open: false, reason: 'Ngoài thời gian được đặt', slots: [] };
}

/** T11: open bookings meeting the customer on a closed day, as the backend lists them. */
function closedDayBookings(): ClosedDayBooking[] {
  const today = businessToday();
  const closed = (iso: string) => {
    const d = businessToday(new Date(iso));
    return d >= today && Boolean(db.storeClosures?.some((c) => c.date === d) || db.recurringClosures?.some((c) => c.date === d.slice(5)));
  };
  return db.bookings
    .filter((b) => ['PENDING_CONFIRMATION', 'CONFIRMED', 'PREPARING', 'RENTED'].includes(b.status))
    .map((b) => ({
      id: b.id, code: b.code, status: b.status, pickup_at: b.pickup_at, due_at: b.due_at,
      on_pickup: b.status !== 'RENTED' && closed(b.pickup_at), on_due: closed(b.due_at),
    }))
    .filter((b) => b.on_pickup || b.on_due);
}

function schedule(input: BookingInput, counter = false) {
  const pkg = db.packages.find((p) => p.id === input.package_id);
  if (!pkg) throw new Refused(400, 'catalog.package_unavailable');
  const day = calendarDay(input.pickup_date, counter);
  if (!day.open) throw new Refused(400, 'rentals.store_closed');
  const start = input.slot_id === 'morning' ? '09:00' : '14:00';
  const pickup = new Date(`${input.pickup_date}T${start}:00+07:00`).getTime();
  const due = pickup + pkg.duration_hours * hour;
  const dueDate = businessToday(new Date(due));
  if (new Date(`${dueDate}T00:00:00Z`).getUTCDay() === weekdayClosed) throw new Refused(400, 'rentals.return_outside_slots');
  return { pkg, pickup, due };
}

interface Priced {
  label: string;
  selection: string;
  kind: 'ITEM' | 'BUNDLE';
  name: string;
  image: BookingLine['image'];
  quantity: number;
  rent: number;
  security: number;
  variants: string[];
}

function priceLines(input: BookingInput): Priced[] {
  return input.lines.map((l) => {
    if (l.kind === 'ITEM') {
      const it = db.items.find((i) => i.id === l.offering_id);
      const variant = it?.variants.find((v) => v.id === l.variant_id);
      const price = it?.prices.find((p) => p.package_id === input.package_id);
      if (!it || !variant) throw new Refused(400, 'catalog.variant_unavailable');
      if (!price) throw new Refused(400, 'catalog.no_price_for_package');
      return {
        label: `${it.name} (${variant.size})`, selection: `Size ${variant.size}`, kind: 'ITEM', name: it.name, image: it.images[0] ?? null, quantity: l.quantity,
        rent: price.amount.amount * l.quantity, security: it.security_deposit.amount * l.quantity, variants: Array.from({ length: l.quantity }, () => variant.id),
      };
    }
    const b = db.bundles.find((x) => x.id === l.offering_id);
    const price = b?.prices.find((p) => p.package_id === input.package_id);
    if (!b) throw new Refused(400, 'catalog.offering_unavailable');
    if (!price) throw new Refused(400, 'catalog.no_price_for_package');
    if (b.components.some((c) => !l.selections?.[c.key])) throw new Refused(400, 'catalog.invalid_selection');
    const variants = b.components.flatMap((c) => Array.from({ length: c.quantity * l.quantity }, () => l.selections?.[c.key] as string));
    const sizes = b.components.map((c) => db.items.find((i) => i.id === c.item_id)?.variants.find((v) => v.id === l.selections?.[c.key])?.size);
    return {
      label: b.name, selection: `Size ${sizes.join(' / ')}`, kind: 'BUNDLE', name: b.name, image: b.images[0] ?? null, quantity: l.quantity,
      rent: price.amount.amount * l.quantity, security: bundleDeposit(b) * l.quantity, variants,
    };
  });
}

function blockOf(pickup: number, due: number) {
  const { default_preparation_hours: prep, default_turnaround_hours: turn } = db.policy.buffers;
  return { start: pickup - prep * hour, end: due + turn * hour };
}

function freeAssets(variant: string, pickup: number, due: number, exceptBooking?: string) {
  const block = blockOf(pickup, due);
  const busy = new Set<string>();
  for (const b of db.bookings) {
    if (b.id === exceptBooking || ['CANCELLED', 'EXPIRED', 'COMPLETED'].includes(b.status)) continue;
    const other = blockOf(new Date(b.pickup_at).getTime(), new Date(b.due_at).getTime());
    if (other.start < block.end && block.start < other.end) b.items.forEach((i) => busy.add(i.asset_id));
  }
  // Decision D33: only READY assets count, however far ahead the booking is.
  return db.assets.filter((a) => a.variant_id === variant && !busy.has(a.id) && a.status === 'READY');
}

function checkAvailability(input: BookingInput, counter = false): Availability {
  const { pickup, due } = schedule(input, counter);
  const lines = priceLines(input);
  const wanted = new Map<string, number>();
  lines.forEach((l) => l.variants.forEach((v) => wanted.set(v, (wanted.get(v) ?? 0) + 1)));
  const shortages: Availability['shortages'] = [];
  for (const [variant, requested] of wanted) {
    const available = freeAssets(variant, pickup, due).length;
    if (available < requested) {
      const a = db.assets.find((x) => x.variant_id === variant);
      shortages.push({ line_ref: variant, label: `${a?.item_name ?? ''} (${a?.size ?? ''})`, requested, available });
    }
  }
  return { available: shortages.length === 0, shortages, pickup_at: new Date(pickup).toISOString(), due_at: new Date(due).toISOString() };
}

const lastContact = (b: MockBooking, can: (p: string) => boolean) => (can('booking.read_all') ? b.contact_notes?.at(-1) ?? null : null);

// In this demo the first late booking endangers the next confirmed one.
function conflictsOf(can: (p: string) => boolean = () => false): ConflictAlert[] {
  const late = db.bookings.find(isOverdue);
  const upcoming = db.bookings.find((b) => b.status === 'CONFIRMED');
  if (!late || !upcoming) return [];
  const actions = itemActions(upcoming, can);
  return [{
    kind: 'OVERDUE', overdue_booking: summaryOf(late), asset_code: late.items[0]?.asset_code ?? '', item_name: late.items[0]?.name ?? '',
    last_contact: lastContact(late, can),
    endangered: [{
      booking: summaryOf(upcoming), allocation_id: actions.length > 0 ? upcoming.items[0]?.allocation_id ?? null : null, actions,
      last_contact: lastContact(upcoming, can),
    }],
  }];
}

function deliveryFee(mode: string) {
  return mode === 'COURIER' ? 30000 : 0;
}

function buildQuote(input: BookingInput, counter = false): Quote {
  const { pickup, due } = schedule(input, counter);
  const lines = priceLines(input);
  const gross = lines.reduce((n, l) => n + l.rent, 0);
  let discount = 0;
  if (input.coupon_code) {
    const c = db.campaigns.find((x) => x.code === input.coupon_code);
    if (!c) throw new Refused(400, 'promotions.coupon_not_found');
    if (c.status !== 'ACTIVE') throw new Refused(400, 'promotions.coupon_inactive');
    discount = c.value_type === 'PERCENT' ? Math.floor(gross * ((c.percent ?? 0) / 100)) : Math.min(c.amount?.amount ?? 0, gross);
  }
  const rent = gross - discount;
  const security = lines.reduce((n, l) => n + l.security, 0);
  const out = deliveryFee(input.outbound);
  const back = deliveryFee(input.return);
  const reservation = Math.ceil(rent * ((db.policy.reservation.rent_percent ?? 0) / 100));
  return {
    lines: lines.map((l) => ({ label: l.label, quantity: l.quantity, list_rent: vnd(l.rent), discount: vnd(0), rent: vnd(l.rent), security: vnd(l.security) })),
    pickup_at: new Date(pickup).toISOString(), due_at: new Date(due).toISOString(), gross_rent: vnd(gross), discount_total: vnd(discount), rent_total: vnd(rent), reservation_deposit: vnd(reservation),
    reservation_treatment: db.policy.reservation.treatment, security_total: vnd(security), delivery_outbound_fee: vnd(out), delivery_return_fee: vnd(back), due_to_confirm: vnd(reservation),
    due_before_handover: vnd(rent + security + out + back), refundable_total: vnd(security), hold_minutes: db.policy.booking.hold_minutes, policy_version: db.policy.version,
  };
}

function placeBooking(input: BookingInput, customerId: string, counter = false, actor = 'Khách hàng'): MockBooking {
  const unpaid = db.bookings.filter((b) => b.customer_id === customerId && b.status === 'PENDING_CONFIRMATION'
    && b.hold_expires_at !== null && Date.now() < new Date(b.hold_expires_at).getTime() && financeOf(b).paid_total.amount === 0);
  if (unpaid.length >= db.policy.booking.max_unpaid_holds) throw new Refused(409, 'rentals.too_many_unpaid_holds');
  const availability = checkAvailability(input, counter);
  if (!availability.available) throw new Refused(409, 'inventory.insufficient');
  const { pkg, pickup, due } = schedule(input, counter);
  const priced = priceLines(input);
  const quote = buildQuote(input, counter);
  const code = nextCode('BK');
  const items: BookingItem[] = [];
  const taken = new Set<string>();
  priced.forEach((l, i) => {
    for (const variant of l.variants) {
      const asset = freeAssets(variant, pickup, due).find((a) => !taken.has(a.id));
      if (!asset) throw new Refused(409, 'inventory.insufficient');
      taken.add(asset.id);
      asset.booking_code = code;
      items.push({ asset_id: asset.id, asset_code: asset.code, asset_status: asset.status, line_id: `L${i + 1}`, name: asset.item_name, variant_label: `${asset.size} · ${asset.color}`, state: 'ALLOCATED', preexisting_issues: '', returned_at: null, conditions: [], inspection_notes: '', allocation_id: `al-${code}-${items.length + 1}`, actions: [] });
    }
  });
  const now = new Date().toISOString();
  const b: MockBooking = {
    id: `b-${code}`, code, customer_id: customerId, status: 'PENDING_CONFIRMATION', pickup_at: new Date(pickup).toISOString(), earliest_pickup_at: new Date(pickup).toISOString(), due_at: new Date(due).toISOString(), outbound: input.outbound, return: input.return,
    package_label: pkg.label, hold_expires_at: new Date(Date.now() + db.policy.booking.hold_minutes * 60_000).toISOString(), created_at: now, handed_over_at: null, returned_at: null,
    lines: priced.map((l, i) => ({ id: `L${i + 1}`, ...lineOffering(input.lines[i] as BookingLineInput), kind: l.kind, name: l.name, image: l.image, selection: l.selection, quantity: l.quantity, list_rent: vnd(l.rent), discount: vnd(0), rent: vnd(l.rent), security: vnd(l.security) })),
    items, transitions: [{ action: 'booking.create', to: 'PENDING_CONFIRMATION', at: now, actor, note: '' }],
    charges: [
      { id: `${code}-rent`, kind: 'RENT', amount: quote.rent_total.amount, reversed: false, reason: '' },
      { id: `${code}-sec`, kind: 'SECURITY_DEPOSIT', amount: quote.security_total.amount, reversed: false, reason: '' },
      ...(quote.delivery_outbound_fee.amount + quote.delivery_return_fee.amount > 0 ? [{ id: `${code}-del`, kind: 'DELIVERY_FEE' as const, amount: quote.delivery_outbound_fee.amount + quote.delivery_return_fee.amount, reversed: false, reason: '' }] : []),
    ],
    payments: [], refunds: [], fees: [], settled: false, modifications: [], contact_notes: [],
  };
  db.bookings.unshift(b);
  return b;
}

/** Where a line's offering lives in the catalog and what it holds now. */
function lineOffering(l: BookingLineInput) {
  const slug = (l.kind === 'ITEM' ? db.items.find((i) => i.id === l.offering_id)?.slug : db.bundles.find((x) => x.id === l.offering_id)?.slug) ?? '';
  return { offering_id: l.offering_id, slug, choice: { variant_id: l.variant_id ?? '', selections: { ...(l.selections ?? {}) } } };
}

// Booking changes. The mock prices a change with the demo catalog so the
// screens can be tried; the real rules (D10, D14) live in the backend.

type MockChange = MockBooking['modifications'][number];
const pendingQuotes = new Map<string, { change: MockChange; lines: BookingLine[]; due_at: string; package_label: string }>();

function requestChange(b: MockBooking, body: ModificationInput, staff: boolean, asker: { id: string; name: string }): MockChange {
  if (openModification(b)) throw new Refused(409, 'rentals.modification_open');
  const current = db.packages.find((p) => p.label === b.package_label);
  const pkg = body.package_id ? db.packages.find((p) => p.id === body.package_id) : current;
  if (!pkg || !current) throw new Refused(400, 'catalog.package_unavailable');
  if (b.status === 'RENTED' && (body.changes.length > 0 || pkg.duration_hours <= current.duration_hours)) throw new Refused(400, 'rentals.after_handover_change');
  if (body.quote && !staff && (b.status === 'RENTED' || Date.now() >= new Date(b.pickup_at).getTime() - db.policy.modification.self_service_cutoff_hours * hour)) {
    throw new Refused(403, 'rentals.self_service_closed');
  }
  const touched = body.package_id ? b.lines.map((l) => l.id) : body.changes.map((c) => c.line_id);
  if (touched.length === 0) throw new Refused(400, 'rentals.nothing_changes');
  const inputs: BookingLineInput[] = b.lines.map((l) => {
    const c = body.changes.find((x) => x.line_id === l.id);
    if (c) return { kind: c.kind, offering_id: c.offering_id, variant_id: c.variant_id, selections: c.selections, quantity: l.quantity };
    return l.kind === 'ITEM'
      ? { kind: 'ITEM', offering_id: l.offering_id, variant_id: l.choice.variant_id, quantity: l.quantity }
      : { kind: 'BUNDLE', offering_id: l.offering_id, selections: l.choice.selections, quantity: l.quantity };
  });
  const priced = priceLines({ package_id: pkg.id, lines: inputs } as BookingInput);
  const after: BookingLine[] = b.lines.map((l, i) => {
    const p = priced[i];
    if (!touched.includes(l.id) || !p) return l;
    const rent = body.store_fault ? Math.min(p.rent, l.rent.amount) : p.rent;
    const security = body.store_fault ? Math.min(p.security, l.security.amount) : p.security;
    return { ...l, ...lineOffering(inputs[i] as BookingLineInput), name: p.name, image: p.image, selection: p.selection, list_rent: vnd(rent), rent: vnd(rent), security: vnd(security) };
  });
  const sum = (ls: BookingLine[], f: (l: BookingLine) => number) => ls.reduce((n, l) => n + f(l), 0);
  const rentBefore = sum(b.lines, (l) => l.rent.amount);
  const secBefore = sum(b.lines, (l) => l.security.amount);
  const rentAfter = sum(after, (l) => l.rent.amount);
  const secAfter = sum(after, (l) => l.security.amount);
  const kinds: ChangeKind[] = [];
  body.changes.forEach((c) => {
    const l = b.lines.find((x) => x.id === c.line_id);
    const k: ChangeKind = l && l.offering_id !== c.offering_id ? 'BUNDLE_CHANGE' : 'SIZE_EXCHANGE';
    if (!kinds.includes(k)) kinds.push(k);
  });
  if (body.package_id) kinds.push(b.status === 'RENTED' ? 'EXTENSION' : 'PACKAGE_CHANGE');
  const required = Math.max(rentAfter - rentBefore, 0) + Math.max(secAfter - secBefore, 0);
  const dueAfter = new Date(new Date(b.pickup_at).getTime() + pkg.duration_hours * hour).toISOString();
  const now = new Date().toISOString();
  const id = nextCode('MD');
  const change: MockChange = {
    id, booking_id: b.id, status: 'REQUESTED', kinds, reason: body.reason, store_fault: Boolean(body.store_fault), self_service: !staff, created_at: now,
    package_before: b.package_label, package_after: body.package_id ? pkg.label : null, due_at_before: b.due_at, due_at_after: null,
    lines: touched.map((lineId) => {
      const before = b.lines.find((l) => l.id === lineId) as BookingLine;
      const next = after.find((l) => l.id === lineId) as BookingLine;
      return { line_id: lineId, before: `${before.name} · ${before.selection}`, after: `${next.name} · ${next.selection}`, rent_before: before.rent, rent_after: null, security_before: before.security, security_after: null };
    }),
    rent_before: vnd(rentBefore), rent_after: null, security_before: vnd(secBefore), security_after: null,
    rent_delta: vnd(rentAfter - rentBefore), security_delta: vnd(secAfter - secBefore), required_payment: vnd(required), paid: vnd(0),
    due_rent: vnd(0), due_security: vnd(0), hold_expires_at: null, quoted_at: null, decided_at: null, decision_note: null,
  };
  pendingQuotes.set(id, { change: { ...change, due_at_after: dueAfter, rent_after: vnd(rentAfter), security_after: vnd(secAfter) }, lines: after, due_at: dueAfter, package_label: pkg.label });
  b.modifications.unshift(change);
  b.requesters = { ...b.requesters, [id]: asker };
  b.transitions.push({ action: 'booking.modify', to: b.status, at: now, actor: asker.name, note: '' });
  if (body.quote) quoteChange(b, change);
  return change;
}

function quoteChange(b: MockBooking, m: MockChange) {
  const q = pendingQuotes.get(m.id);
  if (!q || m.status !== 'REQUESTED') throw new Refused(409, 'rentals.invalid_transition');
  Object.assign(m, {
    due_at_after: q.due_at, rent_after: q.change.rent_after, security_after: q.change.security_after,
    lines: m.lines.map((l) => { const n = q.lines.find((x) => x.id === l.line_id) as BookingLine; return { ...l, rent_after: n.rent, security_after: n.security }; }),
    status: m.required_payment.amount > 0 ? 'AWAITING_PAYMENT' : 'QUOTED', quoted_at: new Date().toISOString(),
    hold_expires_at: new Date(Date.now() + db.policy.modification.hold_minutes * 60_000).toISOString(),
    due_rent: vnd(Math.max(m.rent_delta.amount, 0)), due_security: vnd(Math.max(m.security_delta.amount, 0)),
  });
  b.transitions.push({ action: 'booking.modify', to: b.status, at: new Date().toISOString(), actor: 'Cửa hàng', note: '' });
}

function confirmChange(b: MockBooking, m: MockChange, actor: string) {
  const q = pendingQuotes.get(m.id);
  if (!q || (m.status !== 'QUOTED' && m.status !== 'AWAITING_PAYMENT')) throw new Refused(409, 'rentals.invalid_transition');
  if (m.paid.amount < m.required_payment.amount) throw new Refused(409, 'rentals.insufficient_funds');
  b.lines = q.lines;
  b.due_at = q.due_at;
  b.package_label = q.package_label;
  const rent = b.charges.find((c) => c.kind === 'RENT' && !c.reversed);
  const security = b.charges.find((c) => c.kind === 'SECURITY_DEPOSIT' && !c.reversed);
  if (rent) rent.amount = m.rent_after?.amount ?? rent.amount;
  if (security) security.amount = m.security_after?.amount ?? security.amount;
  if (m.rent_delta.amount < 0) {
    b.refunds.push({ id: `${m.id}-r`, bucket: 'RENTAL', status: 'REQUESTED', amount: vnd(-m.rent_delta.amount), reason: 'Thay đổi đơn làm giảm tiền thuê', at: new Date().toISOString(), actions: [] });
  }
  Object.assign(m, { status: 'CONFIRMED', decided_at: new Date().toISOString(), due_rent: vnd(0), due_security: vnd(0) });
  b.transitions.push({ action: 'booking.modify', to: b.status, at: new Date().toISOString(), actor, note: '' });
}

function changeAccess(id: string | readonly string[] | undefined) {
  const b = db.bookings.find((x) => x.modifications.some((m) => m.id === id));
  if (!b) throw new Refused(404, 'storage.not_found');
  const ctx = bookingAccess(b.id);
  if (!ctx.can('booking.modify_any') && !(ctx.own && ctx.can('booking.modify_own'))) throw new Refused(403, 'identity.forbidden');
  return { ...ctx, m: b.modifications.find((m) => m.id === id) as MockChange };
}

function settleSession(session: MockPaymentSession): MockPaymentSession {
  if (session.status !== 'PENDING') return session;
  if (session.resolve_at !== null && Date.now() >= session.resolve_at) {
    session.status = session.outcome ?? 'FAILED';
    const b = db.bookings.find((x) => x.id === session.booking_id);
    if (b && session.status === 'SUCCEEDED') {
      b.payments.push({ id: session.id, method: 'GATEWAY', amount: session.amount.amount, bucket: session.purpose === 'RESERVATION' ? 'RESERVATION' : 'RENTAL', at: new Date().toISOString() });
      audit('Cổng thanh toán', 'payment.gateway_succeeded', 'booking', b.code);
    }
  } else if (Date.now() >= new Date(session.expires_at).getTime()) {
    session.status = 'EXPIRED';
  }
  return session;
}

function sessionView({ idempotency_key: _key, outcome: _outcome, resolve_at: _at, ...session }: MockPaymentSession): PaymentSession {
  return session;
}

function cancellationFee(b: MockBooking) {
  const rent = financeOf(b).rent_total.amount;
  const notice = (new Date(b.earliest_pickup_at).getTime() - Date.now()) / hour;
  const tiers = [...db.policy.cancellation.tiers].sort((x, y) => y.min_notice_hours - x.min_notice_hours);
  const percent = tiers.find((t) => notice >= t.min_notice_hours)?.fee_percent ?? tiers.at(-1)?.fee_percent ?? 0;
  const fee = Math.floor(rent * (percent / 100));
  const paid = financeOf(b).paid_total.amount;
  return { fee_percent: percent, fee: vnd(fee), refund: vnd(Math.max(0, paid - fee)), owed: vnd(Math.max(0, fee - paid)), basis: 'Theo thời gian còn lại đến giờ nhận' };
}

function setBookingStatus(b: MockBooking, action: string, to: MockBooking['status'], actor: string, note = '') {
  b.status = to;
  b.transitions.push({ action, to, at: new Date().toISOString(), actor, note });
  audit(actor, action, 'booking', b.code, note);
}

function requireAction(b: MockBooking, ctx: { can: (p: string) => boolean }, own: boolean, action: Parameters<typeof actionsFor>[0] extends never ? never : ReturnType<typeof actionsFor>[number]) {
  if (!actionsFor(b, ctx.can, own).includes(action)) throw new Refused(409, 'rentals.invalid_transition');
}

function assetOf(id: string) {
  const a = db.assets.find((x) => x.id === id);
  if (!a) throw new Refused(404, 'storage.not_found');
  return a;
}

function syncAssetView(b: MockBooking) {
  for (const i of b.items) i.asset_status = assetOf(i.asset_id).status;
}

const feeCharge: Record<FeeKind, ChargeKind> = {
  LATE_RETURN: 'LATE_FEE', CLEANING: 'CLEANING_FEE', DAMAGE_REPAIR: 'DAMAGE_FEE', DAMAGE_REPLACEMENT: 'LOSS_FEE', LOST_ITEM: 'LOSS_FEE', REDELIVERY: 'REDELIVERY_FEE',
};

const assetTarget: Record<AssetAction, AssetStatus> = {
  'asset.pass_inspection': 'READY', 'asset.require_cleaning': 'CLEANING', 'asset.complete_cleaning': 'READY', 'asset.send_to_repair': 'REPAIR',
  'asset.complete_repair': 'NEEDS_INSPECTION', 'asset.report_missing': 'MISSING', 'asset.record_found': 'NEEDS_INSPECTION', 'asset.retire': 'RETIRED',
};

function dashboard(days: number): Dashboard {
  const today = businessToday();
  const series = Array.from({ length: days }, (_, i) => {
    const date = addBusinessDays(today, i - days + 1);
    const wave = 900_000 + 700_000 * Math.sin(i / 2.3) + ((i * 7919) % 11) * 110_000;
    return { date, revenue: vnd(Math.max(0, Math.round(wave / 10_000) * 10_000)) };
  });
  const countBy = <K extends string>(rows: K[]) => {
    const m = new Map<K, number>();
    rows.forEach((k) => m.set(k, (m.get(k) ?? 0) + 1));
    return [...m.entries()].sort((a, b) => b[1] - a[1]);
  };
  const rented = db.assets.filter((a) => a.status === 'RENTED').length;
  return {
    range_days: days, revenue_recognized_note: 'Doanh thu ghi nhận khi đơn hoàn tất hoặc khi quyết toán hủy, không gồm tiền bảo đảm và tiền giữ lịch.',
    kpis: [
      { key: 'revenue', value: series.reduce((n, p) => n + p.revenue.amount, 0), change_percent: 12 },
      { key: 'bookings', value: db.bookings.length * 6, change_percent: 8 },
      { key: 'customers', value: 38, change_percent: 5 },
      { key: 'active_rentals', value: db.bookings.filter((b) => b.status === 'RENTED').length, change_percent: null },
      { key: 'utilization', value: Math.round((rented / db.assets.length) * 100), change_percent: null },
      { key: 'overdue', value: db.bookings.filter(isOverdue).length, change_percent: null },
    ],
    revenue_series: series,
    bookings_by_status: countBy(db.bookings.map((b) => b.status)).map(([status, count]) => ({ status, count })),
    inventory_by_status: countBy(db.assets.map((a) => a.status)).map(([status, count]) => ({ status, count })),
    top_offerings: [...db.items, ...db.bundles].sort((a, b) => b.popularity - a.popularity).slice(0, 5).map((o, i) => ({ name: o.name, bookings: 24 - i * 3, revenue: vnd((24 - i * 3) * 320000) })),
  };
}

function publicPolicy(): PublicPolicy {
  const p = db.policy;
  return {
    version: p.version, hold_minutes: p.booking.hold_minutes, max_unpaid_holds: p.booking.max_unpaid_holds, reservation: p.reservation, cancellation: p.cancellation, late_fee: p.late_fee, loss_verification_hours: p.loss_verification_hours,
    reschedule_cutoff_hours: p.booking.reschedule_cutoff_hours, modification_cutoff_hours: p.modification.self_service_cutoff_hours,
  };
}

// ---- Revenue (decision D41) ----
// Kept in memory only: the mock rebuilds booking revenue from the mock ledgers
// and keeps manual entries and reconciliations until the page reloads.

const revenueOf: Partial<Record<string, RevenueCategory>> = {
  RENT: 'RENTAL_REVENUE', DELIVERY_FEE: 'DELIVERY_SERVICE', REDELIVERY_FEE: 'DELIVERY_SERVICE', CLEANING_FEE: 'CLEANING_SERVICE',
  LATE_FEE: 'LATE_RETURN_CHARGE', DAMAGE_FEE: 'DAMAGE_CHARGE', LOSS_FEE: 'LOST_ITEM_COMPENSATION', CANCELLATION_FEE: 'CANCELLATION_CHARGE', OTHER_FEE: 'OTHER_CHARGE',
};
const revenue = {
  profiles: [{
    version: 'tax-2026', taxpayer_type: 'INDIVIDUAL_BUSINESS', annual_revenue_threshold: vnd(1_000_000_000), threshold_effective_from: '2026-01-01',
    warning_percents: [70, 85, 95], effective_from: '2025-12-31T17:00:00Z', effective_until: null,
  }] as TaxProfile[],
  manual: [] as RevenueEntry[],
  marks: new Map<string, Reconciliation>(),
};

function revenueEntries(): RevenueEntry[] {
  const booked = db.bookings.filter((b) => ['COMPLETED', 'CANCELLED', 'EXPIRED'].includes(b.status)).flatMap((b) =>
    b.charges.filter((c) => !c.reversed && revenueOf[c.kind] && c.amount > 0).map((c): RevenueEntry => ({
      id: `rev:${c.id}`, source: 'BOOKING', booking_id: b.id, booking_code: b.code, category: revenueOf[c.kind]!,
      list: vnd(c.amount), discount: vnd(0), net: vnd(c.amount), recognized_at: b.returned_at ?? b.created_at, profile_version: 'tax-2026',
      reverses: null, reason: null, channel: null, note: null, document_ref: null, recorded_by: null,
    })));
  return [...booked, ...revenue.manual].sort((a, b) => b.recognized_at.localeCompare(a.recognized_at));
}

function inPeriod(url: URL, at: string) {
  const day = at.slice(0, 10);
  return day >= (url.searchParams.get('from') ?? '') && day <= (url.searchParams.get('to') ?? '9999');
}

function transactions(): Transaction[] {
  return db.bookings.flatMap((b) => [
    ...b.payments.map((p): Transaction => ({ kind: 'PAYMENT', id: p.id, booking_id: b.id, booking_code: b.code, method: p.method, reference: null,
      amount: vnd(p.amount), buckets: [p.bucket], at: p.at, reconciliation: revenue.marks.get(`PAYMENT:${p.id}`) ?? null })),
    ...b.refunds.filter((r) => r.status === 'SUCCEEDED').map((r): Transaction => ({ kind: 'REFUND', id: r.id, booking_id: b.id, booking_code: b.code,
      method: 'CASH', reference: null, amount: r.amount, buckets: [r.bucket], at: r.at, reconciliation: revenue.marks.get(`REFUND:${r.id}`) ?? null })),
  ]).sort((a, b) => b.at.localeCompare(a.at));
}

const sum = (rows: { amount: number }[]) => vnd(rows.reduce((n, r) => n + r.amount, 0));

const get = (path: string, fn: Parameters<typeof route>[0]) => http.get(`${base}${path}`, route(fn) as never);
const post = (path: string, fn: Parameters<typeof route>[0]) => http.post(`${base}${path}`, route(fn) as never);
const put = (path: string, fn: Parameters<typeof route>[0]) => http.put(`${base}${path}`, route(fn) as never);
const del = (path: string, fn: Parameters<typeof route>[0]) => http.delete(`${base}${path}`, route(fn) as never);

const json = (body: unknown, status = 200) => HttpResponse.json(body as never, { status });
const none = () => new HttpResponse(null, { status: 204 });

export const handlers: HttpHandler[] = [
  // Auth, mirroring internal/httpapi so the app can be walked through without a server.
  get('/auth/me', () => {
    const u = currentUser();
    return u ? json(sessionOf(u)) : fail(401, 'identity.unauthenticated');
  }),
  post('/auth/login', async ({ request }) => {
    const { email, password } = await request.json() as { email: string; password: string };
    const u = db.users.find((x) => x.email === email.toLowerCase());
    if (!u || password !== demoPassword || u.status === 'LOCKED') return fail(401, 'identity.invalid_credentials');
    if (u.mfa_enabled) return json({ status: 'mfa_required', challenge: `mock:${u.id}`, expires_at: new Date(Date.now() + 300_000).toISOString() });
    sessionStorage.setItem(sessionKey, u.id);
    return json(sessionOf(u));
  }),
  post('/auth/login/mfa', async ({ request }) => {
    const { challenge, code } = await request.json() as { challenge: string; code: string };
    const u = db.users.find((x) => `mock:${x.id}` === challenge);
    if (!u) return fail(401, 'identity.invalid_login_challenge');
    if (code !== mfaCode) return fail(400, 'identity.invalid_mfa_code');
    sessionStorage.setItem(sessionKey, u.id);
    return json(sessionOf(u));
  }),
  post('/auth/logout', () => {
    sessionStorage.removeItem(sessionKey);
    return none();
  }),
  post('/auth/register', () => json({ status: 'accepted' }, 202)),
  post('/auth/password-reset', () => json({ status: 'accepted' }, 202)),
  post('/auth/verify-email/resend', () => json({ status: 'accepted' }, 202)),
  post('/auth/password', () => none()),

  // Catalog and store
  get('/catalog/categories', () => json(db.categories.map((c) => ({ ...c, offering_count: offerings().filter((o) => o.card.categories.some((x) => x.id === c.id)).length })))),
  get('/catalog/packages', () => json(db.packages)),
  get('/catalog/offerings', ({ request }) => {
    const url = new URL(request.url);
    const f = (k: string) => url.searchParams.get(k) ?? '';
    const term = norm(f('q'));
    const all = offerings();
    const rows = all.filter(({ card: c }) => (!term || norm(c.name).includes(term)) && (!f('category') || c.categories.some((x) => x.slug === f('category'))) && (!f('kind') || c.kind === f('kind'))
      && (!f('size') || c.sizes.includes(f('size'))) && (!f('color') || c.colors.includes(f('color'))));
    const sort = f('sort');
    rows.sort((a, b) => (sort === 'price_asc' ? a.card.from_price.amount - b.card.from_price.amount : sort === 'price_desc' ? b.card.from_price.amount - a.card.from_price.amount : b.popularity - a.popularity));
    return json({
      ...paged(rows.map((r) => r.card), url),
      facets: { sizes: [...new Set(all.flatMap((r) => r.card.sizes))], colors: [...new Set(all.flatMap((r) => r.card.colors))] },
    });
  }),
  get('/catalog/offerings/:kind/:slug', ({ params }) => {
    const found = params.kind === 'ITEM' ? db.items.find((i) => i.slug === params.slug) : null;
    if (found) return json(itemDetail(found));
    const bundle = params.kind === 'BUNDLE' ? db.bundles.find((b) => b.slug === params.slug) : null;
    return bundle ? json(bundleDetail(bundle)) : fail(404, 'storage.not_found');
  }),
  get('/store/info', () => json(db.store)),
  get('/store/fulfillment-options', () => json({ outbound: ['STORE', 'COURIER'], return: ['STORE', 'COURIER'], zones: [{ id: 'noi-thanh', name: 'Nội thành', wards: [{ code: 'w1', name: 'Phường Bến Nghé' }, { code: 'w2', name: 'Phường Thảo Điền' }, { code: 'w3', name: 'Phường Tân Định' }] }] })),
  get('/store/calendar', ({ request }) => {
    const url = new URL(request.url);
    const from = url.searchParams.get('from') ?? businessToday();
    const to = url.searchParams.get('to') ?? from;
    const days: CalendarDay[] = [];
    for (let d = from; d <= to; d = addBusinessDays(d, 1)) days.push(calendarDay(d));
    const today = businessToday();
    return json({ timezone: 'Asia/Ho_Chi_Minh', min_date: addBusinessDays(today, 2), max_date: addBusinessDays(today, 90), days });
  }),
  get('/policies/public', () => json(publicPolicy())),
  get('/policies/terms', () => json({ terms: db.terms ?? null })),
  post('/admin/terms', async ({ request }) => {
    const { user } = requirePerm('policy.manage');
    const body = await request.json() as RentalTerms & { reason: string };
    if (!body.version?.trim() || !body.title?.trim() || !body.body?.trim() || !body.reason?.trim()) throw new Refused(400, 'validation_failed');
    db.terms = { version: body.version.trim(), title: body.title, body: body.body };
    audit(user.full_name, 'terms.published', 'rental_terms', db.terms.version, body.reason);
    return json(db.terms, 201);
  }),
  get('/me/account-closure', () => {
    const { user } = requireUser();
    const open = db.bookings.some((b) => b.customer_id === user.id && !['COMPLETED', 'CANCELLED', 'EXPIRED'].includes(b.status));
    return json({ request: db.closures?.[user.id] ?? null, blockers: open ? ['OPEN_BOOKING'] : [] });
  }),
  post('/me/account-closure', () => {
    const { user } = requireUser();
    if (db.bookings.some((b) => b.customer_id === user.id && !['COMPLETED', 'CANCELLED', 'EXPIRED'].includes(b.status))) {
      throw new Refused(409, 'retention.closure_blocked');
    }
    if (db.closures?.[user.id]?.status === 'REQUESTED') throw new Refused(409, 'retention.closure_open');
    const request: ClosureRequest = { id: `cl-${Date.now()}`, status: 'REQUESTED', requested_at: new Date().toISOString(), decided_at: null, note: '' };
    db.closures = { ...(db.closures ?? {}), [user.id]: request };
    return json(request, 201);
  }),
  post('/me/account-closure/cancel', () => {
    const { user } = requireUser();
    const request = db.closures?.[user.id];
    if (!request || request.status !== 'REQUESTED') throw new Refused(404, 'storage.not_found');
    Object.assign(request, { status: 'CANCELLED', decided_at: new Date().toISOString(), note: 'withdrawn by the customer' });
    return none();
  }),
  post('/availability', async ({ request }) => json(checkAvailability(await request.json() as BookingInput))),
  post('/quotes', async ({ request }) => json(buildQuote(await request.json() as BookingInput))),

  // Bookings
  post('/bookings', async ({ request }) => {
    const ctx = requirePerm('booking.create_own');
    const input = await request.json() as BookingInput;
    // Decision D50: once terms are published the booking needs that version.
    if (db.terms && !input.accepted_terms) throw new Refused(400, 'rentals.terms_not_accepted');
    if (db.terms && input.accepted_terms !== db.terms.version) throw new Refused(409, 'rentals.terms_outdated');
    const b = placeBooking(input, ctx.user.id);
    if (db.terms) Object.assign(b, { terms_version: db.terms.version, terms_accepted_at: new Date().toISOString() });
    return json(detailOf(b, ctx.can, true), 201);
  }),
  // Booking at the counter (D54).
  get('/ops/customers', ({ request }) => {
    requirePerm('booking.create_any');
    const url = new URL(request.url);
    const email = (url.searchParams.get('email') ?? '').trim().toLowerCase();
    const digits = (url.searchParams.get('phone') ?? '').replace(/\D/g, '').slice(-9);
    if (!email && !digits) throw new Refused(400, 'validation_failed');
    const items = db.users
      .filter((u) => u.status === 'ACTIVE' && u.roles.includes('customer'))
      .filter((u) => (email && u.email.toLowerCase() === email) || (digits.length === 9 && u.phone.replace(/\D/g, '').slice(-9) === digits))
      .map((u) => ({ id: u.id, email: u.email, full_name: u.full_name, phone: `***${u.phone.replace(/\D/g, '').slice(-3)}` }));
    return json({ items });
  }),
  post('/ops/customers', async ({ request }) => {
    const { user } = requirePerm('booking.create_any');
    const body = await request.json() as { email: string; full_name: string; phone: string };
    const email = body.email.trim().toLowerCase();
    if (!email.includes('@') || !body.full_name.trim() || body.phone.replace(/\D/g, '').length < 8) throw new Refused(400, 'validation_failed');
    if (db.users.some((u) => u.email.toLowerCase() === email)) throw new Refused(409, 'identity.customer_exists');
    const created = { id: `u-${Date.now()}`, email, full_name: body.full_name.trim(), phone: body.phone.trim(), roles: ['customer' as const], status: 'ACTIVE' as const,
      password: '', created_at: new Date().toISOString(), mfa_enabled: false, last_seen_at: null };
    db.users.push(created as (typeof db.users)[number]);
    audit(user.full_name, 'user.created_at_counter', 'user', created.id);
    return json({ id: created.id, email, full_name: created.full_name, phone: created.phone }, 201);
  }),
  get('/ops/counter-calendar', ({ request }) => {
    requirePerm('booking.create_any');
    const url = new URL(request.url);
    const from = url.searchParams.get('from') ?? businessToday();
    const to = url.searchParams.get('to') ?? from;
    const days: CalendarDay[] = [];
    for (let d = from; d <= to; d = addBusinessDays(d, 1)) days.push(calendarDay(d, true));
    const today = businessToday();
    return json({ timezone: 'Asia/Ho_Chi_Minh', min_date: today, max_date: addBusinessDays(today, 90), days });
  }),
  post('/ops/quotes', async ({ request }) => {
    requirePerm('booking.create_any');
    return json(buildQuote(await request.json() as BookingInput, true));
  }),
  post('/ops/bookings', async ({ request }) => {
    const ctx = requirePerm('booking.create_any');
    const input = await request.json() as BookingInput & { customer_id: string };
    const customer = db.users.find((u) => u.id === input.customer_id && u.status === 'ACTIVE' && u.roles.includes('customer'));
    if (!customer) throw new Refused(400, 'rentals.not_a_customer');
    if (db.terms && input.accepted_terms !== db.terms.version) throw new Refused(400, 'rentals.terms_not_accepted');
    const b = placeBooking(input, customer.id, true, ctx.user.full_name);
    if (db.terms) Object.assign(b, { terms_version: db.terms.version, terms_accepted_at: new Date().toISOString() });
    audit(ctx.user.full_name, 'booking.created_on_behalf', 'booking', b.id);
    return json(detailOf(b, ctx.can, false), 201);
  }),
  get('/me/bookings', ({ request }) => {
    const ctx = requireUser();
    const url = new URL(request.url);
    const history = url.searchParams.get('scope') === 'history';
    const rows = db.bookings.filter((b) => b.customer_id === ctx.user.id && ['COMPLETED', 'CANCELLED', 'EXPIRED'].includes(b.status) === history);
    return json(paged(rows.map(summaryOf), url));
  }),
  get('/bookings', ({ request }) => {
    requirePerm('booking.read_all');
    const url = new URL(request.url);
    const term = norm(url.searchParams.get('q') ?? '');
    const status = url.searchParams.get('status') ?? '';
    const rows = db.bookings.map(summaryOf).filter((b) => (!status || b.status === status) && (!term || norm(`${b.code} ${b.customer.name} ${b.customer.phone}`).includes(term)));
    return json(paged(rows, url));
  }),
  get('/bookings/:id', ({ params }) => {
    const { b, can, own } = bookingAccess(params.id);
    return json(detailOf(b, can, own));
  }),
  get('/bookings/:id/cancellation-preview', ({ params }) => json(cancellationFee(bookingAccess(params.id).b))),
  post('/bookings/:id/cancel', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    const { reason, note } = await request.json() as { reason: string; note: string };
    requireAction(ctx.b, ctx, ctx.own, reason === 'NO_SHOW' ? 'no_show' : 'cancel');
    const preview = cancellationFee(ctx.b);
    if (preview.fee.amount > 0) ctx.b.charges.push({ id: `${ctx.b.code}-cf`, kind: 'CANCELLATION_FEE', amount: preview.fee.amount, reversed: false, reason: preview.basis });
    ctx.b.charges.filter((c) => c.kind === 'RENT' || c.kind === 'SECURITY_DEPOSIT').forEach((c) => { c.reversed = true; });
    if (preview.refund.amount > 0) ctx.b.refunds.push({ id: `${ctx.b.code}-rc`, bucket: 'RENTAL', status: 'REQUESTED', amount: preview.refund, reason: 'Hoàn khi hủy đơn', at: new Date().toISOString(), actions: [] });
    ctx.b.items.forEach((i) => { assetOf(i.asset_id).booking_code = null; });
    setBookingStatus(ctx.b, 'booking.cancel', 'CANCELLED', ctx.user.full_name, note);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/reschedule', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'reschedule');
    const { pickup_date, slot_id, reason = '' } = await request.json() as { pickup_date: string; slot_id: string; reason?: string };
    const staff = !ctx.own && ctx.can('booking.reschedule_any');
    if (staff && !reason.trim()) throw new Refused(400, 'rentals.reason_required');
    const pkg = db.packages.find((p) => p.label === ctx.b.package_label);
    const { pickup, due } = schedule({ package_id: pkg?.id ?? '', pickup_date, slot_id, outbound: ctx.b.outbound, return: ctx.b.return, lines: [] });
    for (const i of ctx.b.items) {
      if (!freeAssets(assetOf(i.asset_id).variant_id, pickup, due, ctx.b.id).length) throw new Refused(409, 'inventory.insufficient');
    }
    ctx.b.pickup_at = new Date(pickup).toISOString();
    ctx.b.earliest_pickup_at = new Date(Math.min(pickup, new Date(ctx.b.earliest_pickup_at).getTime())).toISOString();
    ctx.b.due_at = new Date(due).toISOString();
    if (ctx.b.status === 'PREPARING') ctx.b.status = 'CONFIRMED';
    ctx.b.transitions.push({ action: 'booking.reschedule', to: ctx.b.status, at: new Date().toISOString(), actor: ctx.user.full_name, note: staff ? reason.trim() : '' });
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/allocations/:allocation/replace', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    if (!ctx.can('rental.prepare')) throw new Refused(403, 'identity.forbidden');
    const { reason = '' } = await request.json() as { reason?: string };
    const item = ctx.b.items.find((i) => i.allocation_id === params.allocation && i.state === 'ALLOCATED');
    if (!item) throw new Refused(400, 'rentals.asset_mismatch');
    if (!itemActions(ctx.b, ctx.can).includes('replace_asset')) throw new Refused(409, 'rentals.invalid_transition');
    if (!reason.trim()) throw new Refused(400, 'rentals.reason_required');
    const old = assetOf(item.asset_id);
    const next = freeAssets(old.variant_id, new Date(ctx.b.pickup_at).getTime(), new Date(ctx.b.due_at).getTime()).find((a) => a.id !== old.id);
    if (!next) throw new Refused(409, 'rentals.no_replacement_asset');
    old.booking_code = null;
    next.booking_code = ctx.b.code;
    Object.assign(item, { asset_id: next.id, asset_code: next.code, asset_status: next.status, allocation_id: `al-${ctx.b.code}-${Date.now()}` });
    ctx.b.transitions.push({ action: 'booking.replace_asset', to: ctx.b.status, at: new Date().toISOString(), actor: ctx.user.full_name, note: `${old.code} → ${next.code}: ${reason.trim()}` });
    audit(ctx.user.full_name, 'booking.replace_asset', 'booking', ctx.b.code, reason.trim());
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/contact-notes', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    if (!ctx.can('booking.read_all') || !ctx.can('rental.return_receive')) throw new Refused(403, 'identity.forbidden');
    const { outcome, note = '' } = await request.json() as { outcome: ContactOutcome; note?: string };
    if (outcome !== 'REACHED' && outcome !== 'UNREACHABLE') throw new Refused(400, 'validation_failed');
    if (!contactable(ctx.b)) throw new Refused(409, 'rentals.contact_closed');
    const saved: ContactNote = { id: `cn-${Date.now()}`, outcome, note: note.trim(), actor: ctx.user.full_name, at: new Date().toISOString() };
    ctx.b.contact_notes = [...(ctx.b.contact_notes ?? []), saved];
    audit(ctx.user.full_name, 'booking.note_contact', 'booking', ctx.b.code, outcome);
    return json(saved, 201);
  }),
  post('/bookings/:id/confirm', ({ params }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'confirm');
    const f = financeOf(ctx.b);
    if (f.paid_total.amount < f.reservation_deposit.amount) throw new Refused(409, 'rentals.insufficient_funds');
    ctx.b.hold_expires_at = null;
    setBookingStatus(ctx.b, 'booking.confirm', 'CONFIRMED', ctx.user.full_name);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/start-preparation', ({ params }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'start_preparation');
    setBookingStatus(ctx.b, 'booking.start_preparation', 'PREPARING', ctx.user.full_name);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/handover', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'handover');
    const body = await request.json() as { checklist_completed: boolean; delivered: { asset_id: string; preexisting_issues: string }[] };
    if (!body.checklist_completed) throw new Refused(400, 'rentals.checklist_incomplete');
    if (financeOf(ctx.b).outstanding.amount > 0) throw new Refused(409, 'rentals.insufficient_funds');
    for (const d of body.delivered) {
      const item = ctx.b.items.find((i) => i.asset_id === d.asset_id);
      if (!item) throw new Refused(409, 'rentals.asset_mismatch');
      item.preexisting_issues = d.preexisting_issues;
      item.state = 'WITH_CUSTOMER';
      const a = assetOf(d.asset_id);
      a.status = 'RENTED';
      a.updated_at = new Date().toISOString();
    }
    ctx.b.handed_over_at = new Date().toISOString();
    syncAssetView(ctx.b);
    setBookingStatus(ctx.b, 'booking.handover', 'RENTED', ctx.user.full_name);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/returns', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'record_return');
    const { asset_ids } = await request.json() as { asset_ids: string[] };
    const now = new Date().toISOString();
    for (const id of asset_ids) {
      const item = ctx.b.items.find((i) => i.asset_id === id);
      if (!item) throw new Refused(409, 'rentals.asset_mismatch');
      item.state = 'RETURNED';
      item.returned_at = now;
      const a = assetOf(id);
      a.status = 'NEEDS_INSPECTION';
      a.updated_at = now;
    }
    syncAssetView(ctx.b);
    if (ctx.b.items.every((i) => i.state === 'RETURNED' || i.state === 'LOST')) {
      ctx.b.returned_at = now;
      setBookingStatus(ctx.b, 'booking.return', 'RETURN_INSPECTION', ctx.user.full_name);
    }
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/report-missing', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'report_missing');
    const { asset_id } = await request.json() as { asset_id: string };
    const item = ctx.b.items.find((i) => i.asset_id === asset_id);
    if (!item) throw new Refused(409, 'rentals.asset_mismatch');
    item.state = 'MISSING_PENDING';
    audit(ctx.user.full_name, 'booking.report_missing', 'booking', ctx.b.code);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/confirm-lost', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'confirm_lost');
    const { asset_id, reason } = await request.json() as { asset_id: string; reason: string };
    const item = ctx.b.items.find((i) => i.asset_id === asset_id);
    if (!item) throw new Refused(409, 'rentals.asset_mismatch');
    item.state = 'LOST';
    assetOf(asset_id).status = 'MISSING';
    syncAssetView(ctx.b);
    if (ctx.b.items.every((i) => i.state === 'RETURNED' || i.state === 'LOST')) setBookingStatus(ctx.b, 'booking.return', 'RETURN_INSPECTION', ctx.user.full_name, reason);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/inspections', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'inspect');
    const body = await request.json() as { asset_id: string; conditions: Condition[]; notes: string; evidence: string[] };
    const needsEvidence = body.conditions.some((c) => ['ABNORMAL_SOILING', 'MINOR_REPAIRABLE', 'MAJOR_REPAIRABLE', 'IRREPARABLE'].includes(c));
    if (needsEvidence && body.evidence.length === 0) throw new Refused(400, 'rentals.evidence_required');
    const item = ctx.b.items.find((i) => i.asset_id === body.asset_id);
    if (!item) throw new Refused(409, 'rentals.asset_mismatch');
    item.conditions = body.conditions;
    item.inspection_notes = body.notes;
    const a = assetOf(body.asset_id);
    a.status = conditionToAsset(body.conditions);
    a.updated_at = new Date().toISOString();
    if (a.status === 'READY') a.booking_code = null;
    syncAssetView(ctx.b);
    audit(ctx.user.full_name, 'booking.inspect_asset', 'booking', ctx.b.code, body.notes);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/fees', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'propose_fee');
    const body = await request.json() as { asset_id: string; kind: FeeKind; amount: { amount: number }; basis: string };
    const code = ctx.b.items.find((i) => i.asset_id === body.asset_id)?.asset_code ?? '';
    const fee = { id: `f-${Date.now()}`, kind: body.kind, status: 'PROPOSED' as const, amount: vnd(body.amount.amount), asset_code: code, basis: body.basis, created_at: new Date().toISOString() };
    ctx.b.fees.push(fee);
    audit(ctx.user.full_name, 'fee.propose', 'booking', ctx.b.code, body.basis);
    return json({ ...fee, actions: [] }, 201);
  }),
  post('/bookings/:id/fees/:fee/decision', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    const { decision, note } = await request.json() as { decision: 'APPROVE' | 'REJECT' | 'WAIVE'; note: string };
    const fee = ctx.b.fees.find((f) => f.id === params.fee);
    if (!fee) throw new Refused(404, 'storage.not_found');
    if (!ctx.can(decision === 'WAIVE' ? 'fee.waive' : 'fee.approve')) throw new Refused(403, 'identity.forbidden');
    if (decision === 'APPROVE') {
      fee.status = 'APPROVED';
      ctx.b.charges.push({ id: `c-${fee.id}`, kind: feeCharge[fee.kind], amount: fee.amount.amount, reversed: false, reason: fee.basis });
    } else if (decision === 'REJECT') {
      fee.status = 'REJECTED';
    } else {
      fee.status = 'WAIVED';
      const charge = ctx.b.charges.find((c) => c.id === `c-${fee.id}`);
      if (charge) charge.reversed = true;
    }
    audit(ctx.user.full_name, `fee.${decision.toLowerCase()}`, 'booking', ctx.b.code, note);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/modifications', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    const body = await request.json() as ModificationInput;
    const acts = actionsFor(ctx.b, ctx.can, ctx.own);
    if (!acts.includes('modify') && !acts.includes('extend')) throw new Refused(ctx.own || ctx.can('booking.modify_any') ? 409 : 403, ctx.own || ctx.can('booking.modify_any') ? 'rentals.invalid_transition' : 'identity.forbidden');
    const m = requestChange(ctx.b, body, ctx.can('booking.modify_any'), { id: ctx.user.id, name: ctx.user.full_name });
    return json(modificationView(ctx.b, m, ctx.can, ctx.own), 201);
  }),
  get('/bookings/:id/modifications', ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    return json(paged(ctx.b.modifications.map((m) => modificationView(ctx.b, m, ctx.can, ctx.own)), new URL(request.url)));
  }),
  post('/modifications/:id/quote', ({ params }) => {
    const ctx = changeAccess(params.id);
    if (!modificationView(ctx.b, ctx.m, ctx.can, ctx.own).actions.includes('quote')) throw new Refused(403, 'rentals.self_service_closed');
    quoteChange(ctx.b, ctx.m);
    return json(modificationView(ctx.b, ctx.m, ctx.can, ctx.own));
  }),
  post('/modifications/:id/confirm', ({ params }) => {
    const ctx = changeAccess(params.id);
    confirmChange(ctx.b, ctx.m, ctx.user.full_name);
    return json(modificationView(ctx.b, ctx.m, ctx.can, ctx.own));
  }),
  post('/modifications/:id/:end', async ({ params, request }) => {
    const ctx = changeAccess(params.id);
    if (params.end !== 'reject' && params.end !== 'cancel') throw new Refused(404, 'storage.not_found');
    if (params.end === 'reject' && !ctx.can('booking.modify_any')) throw new Refused(403, 'identity.forbidden');
    const { note } = await request.json() as { note: string };
    if (!openModification(ctx.b) || openModification(ctx.b)?.id !== ctx.m.id) throw new Refused(409, 'rentals.invalid_transition');
    Object.assign(ctx.m, { status: params.end === 'reject' ? 'REJECTED' : 'CANCELLED', decided_at: new Date().toISOString(), decision_note: params.end === 'reject' ? note : null });
    return json(modificationView(ctx.b, ctx.m, ctx.can, ctx.own));
  }),
  post('/bookings/:id/payments', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    const body = await request.json() as { idempotency_key: string; method: 'CASH' | 'BANK_TRANSFER'; modification_ref?: string; portions: { bucket: 'RENTAL' | 'SECURITY' | 'RESERVATION'; amount: { amount: number } }[] };
    if (body.modification_ref) {
      if (!ctx.can('payment.record')) throw new Refused(403, 'identity.forbidden');
      const m = ctx.b.modifications.find((x) => x.id === body.modification_ref);
      if (!m) throw new Refused(400, 'validation_failed');
      if (ctx.b.payments.some((p) => p.id.startsWith(body.idempotency_key))) return json(detailOf(ctx.b, ctx.can, ctx.own));
      const total = body.portions.reduce((n, p) => n + p.amount.amount, 0);
      if (m.status !== 'AWAITING_PAYMENT' || total > m.required_payment.amount - m.paid.amount) throw new Refused(409, 'payments.exceeds_outstanding');
      body.portions.forEach((p, i) => ctx.b.payments.push({ id: `${body.idempotency_key}-${i}`, method: body.method, amount: p.amount.amount, bucket: p.bucket, at: new Date().toISOString() }));
      m.paid = vnd(m.paid.amount + total);
      if (m.paid.amount >= m.required_payment.amount) confirmChange(ctx.b, m, ctx.user.full_name);
      return json(detailOf(ctx.b, ctx.can, ctx.own));
    }
    requireAction(ctx.b, ctx, ctx.own, 'record_payment');
    if (ctx.b.payments.some((p) => p.id.startsWith(body.idempotency_key))) return json(detailOf(ctx.b, ctx.can, ctx.own));
    const total = body.portions.reduce((n, p) => n + p.amount.amount, 0);
    if (total > financeOf(ctx.b).outstanding.amount) throw new Refused(409, 'payments.exceeds_outstanding');
    body.portions.forEach((p, i) => ctx.b.payments.push({ id: `${body.idempotency_key}-${i}`, method: body.method, amount: p.amount.amount, bucket: p.bucket, at: new Date().toISOString() }));
    audit(ctx.user.full_name, 'payment.record', 'booking', ctx.b.code);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/payment-sessions', async ({ params, request }) => {
    const ctx = bookingAccess(params.id);
    if (!ctx.own) throw new Refused(403, 'identity.forbidden');
    const body = await request.json() as { purpose: PaymentPurpose; channel: PaymentChannel; idempotency_key: string };
    const repeated = db.paymentSessions.find((s) => s.idempotency_key === body.idempotency_key);
    if (repeated) return json(sessionView(repeated));
    const open = db.paymentSessions.find((s) => s.booking_id === ctx.b.id && s.purpose === body.purpose && settleSession(s).status === 'PENDING');
    if (open) return json(sessionView(open));
    const option = paymentOptions(ctx.b, true).find((o) => o.purpose === body.purpose);
    if (!option) throw new Refused(409, 'payments.exceeds_outstanding');
    const id = nextCode('PS');
    const session: MockPaymentSession = {
      id, booking_id: ctx.b.id, booking_code: ctx.b.code, purpose: body.purpose, channel: body.channel, amount: option.amount, status: 'PENDING', checkout_url: `/mock-gateway/${id}`,
      expires_at: new Date(Date.now() + 15 * 60_000).toISOString(), idempotency_key: body.idempotency_key, outcome: null, resolve_at: null,
    };
    db.paymentSessions.unshift(session);
    return json(sessionView(session), 201);
  }),
  get('/payment-sessions/:id', ({ params }) => {
    const { user, can } = requireUser();
    const session = db.paymentSessions.find((s) => s.id === params.id);
    const booking = db.bookings.find((b) => b.id === session?.booking_id);
    if (!session || !booking || (booking.customer_id !== user.id && !can('booking.read_all'))) return fail(404, 'storage.not_found');
    return json(sessionView(settleSession(session)));
  }),
  // Stands in for the provider's webhook: the result arrives a moment after the
  // customer is sent back, which is how a real gateway behaves.
  post('/mock-gateway/:id/complete', async ({ params, request }) => {
    const session = db.paymentSessions.find((s) => s.id === params.id);
    if (!session) return fail(404, 'storage.not_found');
    const { outcome } = await request.json() as { outcome: 'SUCCEEDED' | 'FAILED' };
    session.outcome = outcome;
    session.resolve_at = Date.now() + 2500;
    return none();
  }),
  post('/bookings/:id/settle', ({ params }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'settle');
    const held = financeOf(ctx.b).security_held;
    ctx.b.settled = true;
    if (held.amount > 0) ctx.b.refunds.push({ id: `${ctx.b.code}-rs`, bucket: 'SECURITY', status: 'REQUESTED', amount: held, reason: 'Hoàn tiền bảo đảm sau khấu trừ', at: new Date().toISOString(), actions: [] });
    audit(ctx.user.full_name, 'booking.settle', 'booking', ctx.b.code);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/refunds/:refund/approve', ({ params }) => {
    const ctx = bookingAccess(params.id);
    if (!ctx.can('refund.approve')) throw new Refused(403, 'identity.forbidden');
    const r = ctx.b.refunds.find((x) => x.id === params.refund);
    if (!r) throw new Refused(404, 'storage.not_found');
    r.status = 'APPROVED';
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/refunds/:refund/reject', ({ params }) => {
    const ctx = bookingAccess(params.id);
    if (!ctx.can('refund.approve')) throw new Refused(403, 'identity.forbidden');
    const r = ctx.b.refunds.find((x) => x.id === params.refund);
    if (!r) throw new Refused(404, 'storage.not_found');
    r.status = 'REJECTED';
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/refunds/:refund/payout', ({ params }) => {
    const ctx = bookingAccess(params.id);
    if (!ctx.can('payment.record')) throw new Refused(403, 'identity.forbidden');
    const r = ctx.b.refunds.find((x) => x.id === params.refund);
    if (!r) throw new Refused(404, 'storage.not_found');
    r.status = 'SUCCEEDED';
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),
  post('/bookings/:id/complete', ({ params }) => {
    const ctx = bookingAccess(params.id);
    requireAction(ctx.b, ctx, ctx.own, 'complete');
    setBookingStatus(ctx.b, 'booking.complete', 'COMPLETED', ctx.user.full_name);
    return json(detailOf(ctx.b, ctx.can, ctx.own));
  }),

  // Operations
  get('/ops/overview', () => {
    const { can } = requirePerm('booking.read_all');
    const today = businessToday();
    const live = db.bookings.filter((b) => !['CANCELLED', 'EXPIRED', 'COMPLETED'].includes(b.status));
    const on = (iso: string) => businessToday(new Date(iso)) === today;
    const queue = live.filter((b) => actionsFor(b, can, false).some((a) => ['confirm', 'start_preparation', 'handover', 'inspect'].includes(a)) || isOverdue(b));
    return json({
      date: today,
      counters: {
        pending_confirmation: live.filter((b) => b.status === 'PENDING_CONFIRMATION').length, to_prepare: live.filter((b) => b.status === 'CONFIRMED').length,
        handovers_today: live.filter((b) => b.status === 'PREPARING' && on(b.pickup_at)).length, returns_today: live.filter((b) => b.status === 'RENTED' && on(b.due_at)).length,
        inspections_open: live.filter((b) => b.status === 'RETURN_INSPECTION').length, overdue: live.filter(isOverdue).length, conflicts: conflictsOf().length,
        returns_to_book: 0, // the mock keeps no courier shipments
        assets_blocked: db.assets.filter((a) => !['READY', 'RENTED', 'RETIRED'].includes(a.status)).length,
      },
      queue: queue.map(summaryOf),
    });
  }),
  get('/ops/schedule', ({ request }) => {
    requirePerm('booking.read_all');
    const url = new URL(request.url);
    const from = url.searchParams.get('from') ?? '';
    const to = url.searchParams.get('to') ?? '';
    const inRange = (iso: string) => { const d = businessToday(new Date(iso)); return d >= from && d <= to; };
    const live = db.bookings.filter((b) => !['CANCELLED', 'EXPIRED', 'COMPLETED'].includes(b.status));
    return json([
      ...live.filter((b) => ['PENDING_CONFIRMATION', 'CONFIRMED', 'PREPARING'].includes(b.status) && inRange(b.pickup_at)).map((b) => ({ id: `${b.id}-out`, kind: 'HANDOVER', at: b.pickup_at, mode: b.outbound, booking: summaryOf(b) })),
      ...live.filter((b) => b.status === 'RENTED' && inRange(b.due_at)).map((b) => ({ id: `${b.id}-in`, kind: 'RETURN', at: b.due_at, mode: b.return, booking: summaryOf(b) })),
    ]);
  }),
  get('/ops/alerts', () => {
    const { can } = requirePerm('booking.read_all', 'inventory.read');
    const overdue = can('booking.read_all') ? db.bookings.filter(isOverdue) : [];
    return json({
      overdue: overdue.map((b) => ({
        booking: summaryOf(b), overdue_hours: Math.ceil((Date.now() - new Date(b.due_at).getTime()) / hour), items_out: b.items.filter((i) => i.state === 'WITH_CUSTOMER').length,
        last_contact: lastContact(b, can),
      })),
      conflicts: conflictsOf(can),
    });
  }),

  // Inventory
  get('/inventory/assets', ({ request }) => {
    const { can } = requirePerm('inventory.read');
    const url = new URL(request.url);
    const term = norm(url.searchParams.get('q') ?? '');
    const status = url.searchParams.get('status') ?? '';
    const rows = db.assets.filter((a) => (!status || a.status === status) && (!term || norm(`${a.code} ${a.sku} ${a.item_name}`).includes(term))).map(({ history: _history, ...a }) => ({ ...a, actions: assetActions(a, can) }));
    return json(paged(rows, url));
  }),
  get('/inventory/assets/:id/history', ({ params }) => {
    requirePerm('inventory.read');
    return json([...(db.assets.find((a) => a.id === params.id)?.history ?? [])].reverse());
  }),
  post('/inventory/assets/:id/status', async ({ params, request }) => {
    const { can, user } = requirePerm('inventory.read');
    const a = assetOf(params.id as string);
    const body = await request.json() as { action: AssetAction; reason: string; checklist_completed: boolean };
    if (!assetActions(a, can).includes(body.action)) throw new Refused(409, 'inventory.invalid_asset_transition');
    const to = assetTarget[body.action];
    a.history.push({ action: body.action, from: a.status, to, at: new Date().toISOString(), actor: user.full_name, reason: body.reason });
    a.status = to;
    a.note = body.reason;
    a.updated_at = new Date().toISOString();
    audit(user.full_name, body.action, 'asset', a.code, body.reason);
    return json({ ...a, actions: assetActions(a, can) });
  }),
  post('/inventory/assets', async ({ request }) => {
    const { user } = requirePerm('inventory.manage');
    const { code, variant_id } = await request.json() as { code: string; variant_id: string };
    const owner = db.items.find((i) => i.variants.some((v) => v.id === variant_id || v.sku === variant_id));
    const variant = owner?.variants.find((v) => v.id === variant_id || v.sku === variant_id);
    if (!owner || !variant) return fail(400, 'catalog.variant_unavailable');
    if (db.assets.some((a) => a.code === code)) return fail(409, 'storage.duplicate');
    const now = new Date().toISOString();
    const asset = { id: `a-${code}`, code, variant_id: variant.id, sku: variant.sku, item_name: owner.name, size: variant.size, color: variant.color, status: 'NEEDS_INSPECTION' as const, note: '', booking_code: null, updated_at: now, actions: [], history: [{ action: 'asset.intake', from: null, to: 'NEEDS_INSPECTION' as const, at: now, actor: user.full_name, reason: '' }] };
    db.assets.unshift(asset);
    audit(user.full_name, 'asset.intake', 'asset', code);
    return json(asset, 201);
  }),

  // Account and support
  get('/me/profile', () => {
    const { user } = requireUser();
    return json({ email: user.email, full_name: user.full_name, phone: user.phone });
  }),
  put('/me/profile', async ({ request }) => {
    const { user } = requireUser();
    const body = await request.json() as { full_name: string; phone: string };
    user.full_name = body.full_name;
    user.phone = body.phone;
    return json({ email: user.email, ...body });
  }),
  get('/me/support-requests', () => {
    const { user } = requireUser();
    return json(db.support.filter((s) => s.customer_name === user.full_name));
  }),
  post('/me/support-requests', async ({ request }) => {
    const { user } = requireUser();
    const body = await request.json() as { topic: 'OTHER'; subject: string; booking_code: string; message: string };
    const now = new Date().toISOString();
    const created = {
      id: `s${Date.now()}`, code: nextCode('HT'), topic: body.topic, subject: body.subject, status: 'OPEN' as const, booking_code: body.booking_code || null, customer_name: user.full_name, created_at: now,
      messages: [{ from: 'CUSTOMER' as const, author: user.full_name, body: body.message, at: now }],
    };
    db.support.unshift(created);
    return json(created, 201);
  }),
  // Delivery runs in manual mode on the real server; the mock keeps no shipments,
  // so delivery complaints (D20) never apply here.
  get('/bookings/:id/deliveries', () => json({ items: [] })),
  get('/delivery-complaints', () => {
    requirePerm('delivery.read_all');
    return json({ items: [] });
  }),
  post('/bookings/:id/delivery-complaints', ({ params }) => {
    bookingAccess(params.id);
    throw new Refused(400, 'rentals.complaint_not_allowed');
  }),
  post('/delivery-complaints/:id/:decision', () => {
    requirePerm('delivery.manage');
    throw new Refused(404, 'storage.not_found');
  }),
  post('/evidence', () => {
    requirePerm('complaint.create_own', 'delivery.manage');
    throw new Refused(409, 'media.evidence_unavailable');
  }),
  get('/delivery/tasks', ({ request }) => {
    requirePerm('delivery.read_all');
    return json(paged([], new URL(request.url)));
  }),
  get('/support-requests', () => {
    requirePerm('support.handle');
    return json(db.support);
  }),
  post('/support-requests/:id/replies', async ({ params, request }) => {
    const { user } = requirePerm('support.handle');
    const body = await request.json() as { message: string; resolve: boolean };
    const s = db.support.find((x) => x.id === params.id);
    if (!s) return fail(404, 'storage.not_found');
    s.messages.push({ from: 'STAFF', author: user.full_name, body: body.message, at: new Date().toISOString() });
    s.status = body.resolve ? 'RESOLVED' : 'IN_PROGRESS';
    return json(s);
  }),

  // Revenue and reconciliation (decision D41)
  get('/admin/tax/profiles', () => {
    requirePerm('revenue.read', 'tax.manage');
    return json({ items: revenue.profiles });
  }),
  post('/admin/tax/profiles', async ({ request }) => {
    const { user } = requirePerm('tax.manage');
    const body = await request.json() as TaxProfileInput;
    const marks = body.warning_percents;
    if (!body.version || marks.length === 0 || marks.some((m, i) => m < 1 || m > 99 || (i > 0 && m <= marks[i - 1]!))) return fail(400, 'tax.profile_invalid');
    if (body.effective_from < businessToday()) return fail(409, 'tax.profile_retroactive');
    const from = new Date(`${body.effective_from}T00:00:00+07:00`).toISOString();
    const last = revenue.profiles.at(-1);
    if (last) last.effective_until = from;
    const p: TaxProfile = { ...body, taxpayer_type: 'INDIVIDUAL_BUSINESS', effective_from: from, effective_until: null };
    revenue.profiles.push(p);
    audit(user.full_name, 'tax.profile_added', 'tax_profile', p.version);
    return json(p, 201);
  }),
  get('/admin/revenue/year', ({ request }) => {
    requirePerm('revenue.read');
    const year = Number(new URL(request.url).searchParams.get('year')) || Number(businessToday().slice(0, 4));
    const p = revenue.profiles.at(-1)!;
    const rows = revenueEntries().filter((e) => e.recognized_at.startsWith(String(year)));
    const total = rows.reduce((n, e) => n + e.net.amount, 0);
    const th = p.annual_revenue_threshold.amount;
    const mark = [...p.warning_percents].reverse().find((m) => total > 0 && total * 100 >= th * m) ?? 0;
    const by = new Map<RevenueCategory, number>();
    rows.forEach((e) => by.set(e.category, (by.get(e.category) ?? 0) + e.net.amount));
    return json({
      year, has_profile: true, pending_bookings: 0, profile_version: p.version, list: sum(rows.map((e) => e.list)), discount: sum(rows.map((e) => e.discount)),
      revenue: vnd(total), threshold: p.annual_revenue_threshold, percent: Math.floor((total * 100) / th),
      level: total > th ? 'EXCEEDED' : mark ? 'WARNING' : 'BELOW', mark, marks: p.warning_percents,
      by_category: [...by].map(([category, amount]) => ({ category, amount: vnd(amount) })),
    });
  }),
  get('/admin/revenue/report', ({ request }) => {
    requirePerm('revenue.read');
    const url = new URL(request.url);
    const group = url.searchParams.get('group') ?? 'month';
    const start = (d: string) => group === 'day' ? d : group === 'year' ? `${d.slice(0, 4)}-01-01`
      : group === 'quarter' ? `${d.slice(0, 4)}-${String(Math.floor((Number(d.slice(5, 7)) - 1) / 3) * 3 + 1).padStart(2, '0')}-01` : `${d.slice(0, 7)}-01`;
    const rows = new Map<string, { period: string; category: RevenueCategory; entries: number; list: number; discount: number; net: number }>();
    revenueEntries().filter((e) => inPeriod(url, e.recognized_at)).forEach((e) => {
      const period = start(e.recognized_at.slice(0, 10));
      const key = `${period}|${e.category}`;
      const r = rows.get(key) ?? { period, category: e.category, entries: 0, list: 0, discount: 0, net: 0 };
      r.entries++; r.list += e.list.amount; r.discount += e.discount.amount; r.net += e.net.amount;
      rows.set(key, r);
    });
    return json({ group, rows: [...rows.values()].sort((a, b) => a.period.localeCompare(b.period))
      .map((r) => ({ ...r, list: vnd(r.list), discount: vnd(r.discount), net: vnd(r.net) })) });
  }),
  get('/admin/revenue/entries', ({ request }) => {
    requirePerm('revenue.read');
    const url = new URL(request.url);
    const q = url.searchParams;
    return json(paged(revenueEntries().filter((e) => inPeriod(url, e.recognized_at) && (!q.get('source') || e.source === q.get('source'))
      && (!q.get('category') || e.category === q.get('category')) && (!q.get('booking') || e.booking_code === q.get('booking'))), url));
  }),
  get('/admin/revenue/entries.csv', ({ request }) => {
    requirePerm('revenue.read');
    const url = new URL(request.url);
    const lines = revenueEntries().filter((e) => inPeriod(url, e.recognized_at))
      .map((e) => [e.recognized_at.slice(0, 10), e.id, e.source, e.booking_code ?? '', e.category, e.net.amount].join(','));
    return new HttpResponse(['recognized_date,entry_id,source,booking_code,category,net', ...lines].join('\n'), { headers: { 'Content-Type': 'text/csv; charset=utf-8' } });
  }),
  post('/admin/revenue/entries', async ({ request }) => {
    const { user } = requirePerm('revenue.record');
    const body = await request.json() as ManualRevenueInput;
    if (!body.channel.trim() || body.amount.amount <= 0) return fail(400, 'tax.entry_invalid');
    if (body.date > businessToday()) return fail(400, 'tax.entry_future');
    const e: RevenueEntry = { id: `m${Date.now()}`, source: 'MANUAL', booking_id: null, booking_code: null, category: body.category, list: body.amount,
      discount: vnd(0), net: body.amount, recognized_at: new Date(`${body.date}T00:00:00+07:00`).toISOString(), profile_version: 'tax-2026',
      reverses: null, reason: null, channel: body.channel.trim(), note: body.note || null, document_ref: body.document_ref || null, recorded_by: user.id };
    revenue.manual.push(e);
    audit(user.full_name, 'revenue.manual_recorded', 'revenue_entry', e.id);
    return json(e, 201);
  }),
  post('/admin/revenue/entries/:id/reverse', async ({ params, request }) => {
    const { user } = requirePerm('revenue.record');
    const { reason } = await request.json() as { reason: string };
    const e = revenue.manual.find((x) => x.id === params.id);
    if (!e) return fail(404, 'storage.not_found');
    if (e.reverses) return fail(409, 'tax.entry_is_reversal');
    if (revenue.manual.some((x) => x.reverses === e.id)) return fail(409, 'tax.entry_reversed');
    const neg = (m: { amount: number }) => vnd(-m.amount);
    const r: RevenueEntry = { ...e, id: `m${Date.now()}`, list: neg(e.list), discount: neg(e.discount), net: neg(e.net), recognized_at: new Date().toISOString(),
      reverses: e.id, reason, recorded_by: user.id };
    revenue.manual.push(r);
    audit(user.full_name, 'revenue.manual_reversed', 'revenue_entry', e.id, reason);
    return json(r, 201);
  }),
  get('/admin/finance/cash-flow', ({ request }) => {
    requirePerm('revenue.read');
    const url = new URL(request.url);
    const tx = transactions().filter((t) => inPeriod(url, t.at));
    const moved = (kind: TxnKind) => {
      const by = new Map<string, Transaction[]>();
      tx.filter((t) => t.kind === kind).forEach((t) => {
        const key = `${t.method}|${t.buckets[0]}`;
        by.set(key, [...(by.get(key) ?? []), t]);
      });
      return [...by.values()].map((ts) => ({ method: ts[0]!.method, bucket: ts[0]!.buckets[0]!, count: ts.length, amount: sum(ts.map((t) => t.amount)) }));
    };
    const open = db.bookings.filter((b) => !['COMPLETED', 'CANCELLED', 'EXPIRED'].includes(b.status));
    const held = (bk: string) => sum(open.flatMap((b) => b.payments.filter((p) => p.bucket === bk)));
    const waiting = db.bookings.flatMap((b) => b.refunds.filter((r) => ['REQUESTED', 'APPROVED', 'PROCESSING'].includes(r.status)).map((r) => r.amount));
    return json({
      received: moved('PAYMENT'), refunded: moved('REFUND'),
      position: { security_held: held('SECURITY'), reservation_held: held('RESERVATION'), owed_ended: vnd(0), owed_ended_bookings: 0, due_open: vnd(0),
        pending_refunds: sum(waiting), pending_payments: vnd(0), overpaid: vnd(0) },
    });
  }),
  // The mock keeps no courier shipments, so no final carrier fees either.
  get('/admin/finance/freight', () => {
    requirePerm('payment.reconcile');
    return json({ items: [], flagged: 0, store_cost: vnd(0) });
  }),
  get('/admin/finance/reconciliation', ({ request }) => {
    requirePerm('revenue.read');
    const url = new URL(request.url);
    const tx = transactions().filter((t) => inPeriod(url, t.at));
    const open = tx.filter((t) => !t.reconciliation);
    const entries = revenueEntries().filter((e) => inPeriod(url, e.recognized_at));
    const other = entries.filter((e) => e.category === 'OTHER_CHARGE');
    return json({
      recognised: sum(entries.map((e) => e.net)), received: sum(tx.filter((t) => t.kind === 'PAYMENT').map((t) => t.amount)),
      refunded: sum(tx.filter((t) => t.kind === 'REFUND').map((t) => t.amount)),
      ended_bookings: db.bookings.filter((b) => ['COMPLETED', 'CANCELLED', 'EXPIRED'].includes(b.status)).length,
      mismatched: { items: [], total: 0 }, unreconciled: { items: open.slice(0, 50), total: open.length },
      attention: { items: [], total: 0 }, unrecognised: { items: [], total: 0 }, other_charges: { items: other, total: other.length },
    });
  }),
  get('/admin/finance/transactions', ({ request }) => {
    requirePerm('revenue.read');
    const url = new URL(request.url);
    const kind = url.searchParams.get('kind') ?? '';
    const done = url.searchParams.get('reconciled') ?? '';
    return json(paged(transactions().filter((t) => inPeriod(url, t.at) && (!kind || t.kind === kind)
      && (!done || (t.reconciliation !== null) === (done === 'true'))), url));
  }),
  post('/admin/finance/transactions/:kind/:id/reconcile', async ({ params, request }) => {
    const { user } = requirePerm('payment.reconcile');
    const body = await request.json() as { statement_ref: string; note: string };
    const key = `${String(params.kind).toUpperCase()}:${String(params.id)}`;
    if (!transactions().some((t) => `${t.kind}:${t.id}` === key)) return fail(409, 'payments.not_reconcilable');
    if (revenue.marks.has(key)) return fail(409, 'payments.already_reconciled');
    const r: Reconciliation = { id: `rc${Date.now()}`, statement_ref: body.statement_ref, note: body.note || null, by: user.id, at: new Date().toISOString() };
    revenue.marks.set(key, r);
    audit(user.full_name, 'payment.reconciled', 'reconciliation', r.id);
    return json(r, 201);
  }),
  post('/admin/finance/reconciliations/:id/revoke', async ({ params, request }) => {
    const { user } = requirePerm('payment.reconcile');
    const { reason } = await request.json() as { reason: string };
    const key = [...revenue.marks].find(([, r]) => r.id === params.id)?.[0];
    if (!key) return fail(404, 'storage.not_found');
    revenue.marks.delete(key);
    audit(user.full_name, 'payment.reconciliation_revoked', 'reconciliation', String(params.id), reason);
    return none();
  }),
  // Admin
  get('/admin/dashboard', ({ request }) => {
    requirePerm('revenue.read', 'policy.manage');
    return json(dashboard(Number(new URL(request.url).searchParams.get('range_days')) || 30));
  }),
  get('/admin/users', ({ request }) => {
    requirePerm('user.role_manage');
    const url = new URL(request.url);
    const term = norm(url.searchParams.get('q') ?? '');
    const role = url.searchParams.get('role') ?? '';
    const rows = db.users.filter((u) => (!role || u.roles.includes(role as Role)) && (!term || norm(`${u.full_name} ${u.email}`).includes(term))).map(({ password: _p, ...u }) => u);
    return json(paged(rows, url));
  }),
  get('/admin/users/:id', ({ params }) => {
    requirePerm('user.role_manage');
    const u = db.users.find((x) => x.id === params.id);
    if (!u) return fail(404, 'storage.not_found');
    return json({ id: u.id, email: u.email, status: u.status, roles: u.roles, created_at: u.created_at });
  }),
  put('/admin/users/:id/roles/:role', async ({ params, request }) => {
    const { user } = requirePerm('user.role_manage');
    const { reason } = await request.json() as { reason: string };
    if (params.id === user.id) return fail(403, 'identity.self_role_change');
    const u = db.users.find((x) => x.id === params.id);
    if (!u) return fail(404, 'storage.not_found');
    u.roles = [...new Set([...u.roles, params.role as Role])];
    audit(user.full_name, 'user.role_grant', 'user', u.id, reason);
    return none();
  }),
  del('/admin/users/:id/roles/:role', async ({ params, request }) => {
    const { user } = requirePerm('user.role_manage');
    const { reason } = await request.json() as { reason: string };
    if (params.id === user.id) return fail(403, 'identity.self_role_change');
    const u = db.users.find((x) => x.id === params.id);
    if (!u) return fail(404, 'storage.not_found');
    u.roles = u.roles.filter((r) => r !== params.role);
    audit(user.full_name, 'user.role_revoke', 'user', u.id, reason);
    return none();
  }),
  post('/admin/users/:id/lock', async ({ params, request }) => {
    const { user } = requirePerm('user.lock');
    const u = db.users.find((x) => x.id === params.id);
    if (!u) return fail(404, 'storage.not_found');
    u.status = 'LOCKED';
    audit(user.full_name, 'user.lock', 'user', u.id, (await request.json() as { reason: string }).reason);
    return none();
  }),
  post('/admin/users/:id/unlock', async ({ params, request }) => {
    const { user } = requirePerm('user.lock');
    const u = db.users.find((x) => x.id === params.id);
    if (!u) return fail(404, 'storage.not_found');
    u.status = 'ACTIVE';
    audit(user.full_name, 'user.unlock', 'user', u.id, (await request.json() as { reason: string }).reason);
    return none();
  }),
  get('/admin/profile-retention', ({ request }) => {
    requirePerm('customer.profile_erase');
    // The mock store has no accounts unused for 24 months.
    return json(paged([], new URL(request.url)));
  }),
  get('/admin/account-closures', () => {
    requirePerm('customer.profile_erase');
    const items = Object.entries(db.closures ?? {}).filter(([, c]) => c.status === 'REQUESTED').map(([userId, c]) => {
      const u = db.users.find((x) => x.id === userId);
      return { ...c, user_id: userId, email: u?.email ?? '', full_name: u?.full_name ?? '', blockers: [] };
    });
    return json({ items });
  }),
  post('/admin/account-closures/:id/:decision', async ({ params, request }) => {
    const { user } = requirePerm('customer.profile_erase');
    const { reason = '' } = await request.json() as { reason?: string };
    if (!reason.trim()) throw new Refused(400, 'retention.reason_required');
    const entry = Object.entries(db.closures ?? {}).find(([, c]) => c.id === params.id);
    if (!entry) throw new Refused(404, 'storage.not_found');
    const [userId, c] = entry;
    if (c.status !== 'REQUESTED') throw new Refused(409, 'retention.closure_decided');
    const complete = params.decision === 'complete';
    Object.assign(c, { status: complete ? 'COMPLETED' : 'REJECTED', decided_at: new Date().toISOString(), note: reason.trim() });
    const u = db.users.find((x) => x.id === userId);
    if (complete && u) Object.assign(u, { status: 'CLOSED', full_name: '', phone: '' });
    audit(user.full_name, complete ? 'customer.account_closed' : 'customer.closure_rejected', 'user', userId, reason.trim());
    return none();
  }),
  post('/admin/users/:id/profile-erase', () => {
    requirePerm('customer.profile_erase');
    return fail(409, 'retention.profile_kept');
  }),
  post('/admin/users/:id/mfa-reset', () => {
    requirePerm('user.lock');
    return none();
  }),
  get('/admin/permission-matrix', () => {
    requirePerm('policy.manage');
    return json(db.matrix);
  }),
  post('/admin/permission-matrix', async ({ request }) => {
    const { user } = requirePerm('policy.manage');
    const body = await request.json() as typeof db.matrix & { reason: string };
    db.matrix = { version: body.version, matrix: body.matrix };
    audit(user.full_name, 'permission_matrix.publish', 'permission_matrix', body.version, body.reason);
    return json(db.matrix, 201);
  }),
  get('/admin/audit-events', ({ request }) => {
    requirePerm('audit.read');
    const url = new URL(request.url);
    const term = norm(url.searchParams.get('q') ?? '');
    const result = url.searchParams.get('result') ?? '';
    return json(paged(db.audit.filter((e) => (!result || e.result === result) && (!term || norm(`${e.actor} ${e.action} ${e.resource_id}`).includes(term))), url));
  }),
  post('/admin/media/images', async ({ request }) => {
    requirePerm('catalog.manage');
    return json({ url: URL.createObjectURL(await request.blob()) }, 201);
  }),
  get('/admin/catalog/items', () => { requirePerm('catalog.manage'); return json(db.items); }),
  post('/admin/catalog/items', async ({ request }) => {
    requirePerm('catalog.manage');
    const body = await request.json() as (typeof db.items)[number];
    const created = { ...body, id: body.slug, version: 1, asset_count: 0, popularity: 0, variants: body.variants.map((v) => ({ ...v, id: v.id || v.sku })) };
    db.items.unshift(created);
    return json(created, 201);
  }),
  put('/admin/catalog/items/:id', async ({ params, request }) => {
    requirePerm('catalog.manage');
    const i = db.items.findIndex((x) => x.id === params.id);
    const current = db.items[i];
    if (!current) return fail(404, 'storage.not_found');
    const body = await request.json() as (typeof db.items)[number];
    db.items[i] = { ...current, ...body, id: current.id, version: current.version + 1, variants: body.variants.map((v) => ({ ...v, id: v.id || v.sku })) };
    return json(db.items[i]);
  }),
  get('/admin/catalog/bundles', () => { requirePerm('catalog.manage'); return json(db.bundles); }),
  post('/admin/catalog/bundles', async ({ request }) => {
    requirePerm('catalog.manage');
    const body = await request.json() as (typeof db.bundles)[number];
    const created = { ...body, id: body.slug, version: 1, popularity: 0 };
    db.bundles.unshift(created);
    return json(created, 201);
  }),
  put('/admin/catalog/bundles/:id', async ({ params, request }) => {
    requirePerm('catalog.manage');
    const i = db.bundles.findIndex((x) => x.id === params.id);
    const current = db.bundles[i];
    if (!current) return fail(404, 'storage.not_found');
    db.bundles[i] = { ...current, ...(await request.json() as (typeof db.bundles)[number]), id: current.id, version: current.version + 1 };
    return json(db.bundles[i]);
  }),
  post('/admin/catalog/categories', async ({ request }) => {
    requirePerm('catalog.manage');
    const body = await request.json() as { name: string; slug: string };
    if (db.categories.some((c) => c.slug === body.slug)) return fail(409, 'storage.duplicate');
    const created = { id: `c-${body.slug}`, image: null, ...body };
    db.categories.push(created);
    return json({ ...created, offering_count: 0 }, 201);
  }),
  put('/admin/catalog/categories/:id', async ({ params, request }) => {
    requirePerm('catalog.manage');
    const c = db.categories.find((x) => x.id === params.id);
    if (!c) return fail(404, 'storage.not_found');
    Object.assign(c, await request.json());
    return json({ ...c, offering_count: 0 });
  }),
  post('/admin/catalog/packages', async ({ request }) => {
    requirePerm('catalog.manage');
    const body = await request.json() as (typeof db.packages)[number];
    const created = { ...body, id: `pkg-${body.code.toLowerCase()}` };
    db.packages.push(created);
    return json(created, 201);
  }),
  put('/admin/catalog/packages/:id', async ({ params, request }) => {
    requirePerm('catalog.manage');
    const p = db.packages.find((x) => x.id === params.id);
    if (!p) return fail(404, 'storage.not_found');
    Object.assign(p, await request.json());
    return json(p);
  }),
  get('/admin/policies/active', () => { requirePerm('policy.manage'); return json(db.policy); }),
  post('/admin/policies', async ({ request }) => {
    const { user } = requirePerm('policy.manage');
    const body = await request.json() as { policy: typeof db.policy; reason: string };
    db.policy = { ...body.policy, published_at: new Date().toISOString(), published_by: user.full_name };
    audit(user.full_name, 'policy.publish', 'policy', db.policy.version, body.reason);
    return json(db.policy, 201);
  }),
  get('/admin/store-calendar', () => {
    requirePerm('policy.manage');
    const today = businessToday();
    const slots = [0, 2, 3, 4, 5, 6].flatMap((weekday) => [
      { kind: 'COUNTER' as const, weekday, id: 'morning', start: '09:00', end: '12:00' },
      { kind: 'COUNTER' as const, weekday, id: 'afternoon', start: '14:00', end: '18:00' },
    ]);
    return json({
      timezone: 'Asia/Ho_Chi_Minh', slots,
      closures: (db.storeClosures ?? []).filter((c) => c.date >= today).sort((a, b) => a.date.localeCompare(b.date)),
      recurring_closures: [...(db.recurringClosures ?? [])].sort((a, b) => a.date.localeCompare(b.date)),
      affected_bookings: closedDayBookings(),
    });
  }),
  post('/admin/store-calendar/:kind', async ({ params, request }) => {
    const { user } = requirePerm('policy.manage');
    const body = await request.json() as StoreClosure;
    const recurring = params.kind === 'recurring-closures';
    const valid = recurring ? /^\d{2}-\d{2}$/.test(body.date) : /^\d{4}-\d{2}-\d{2}$/.test(body.date);
    if (!valid || !body.reason?.trim()) throw new Refused(400, 'validation_failed');
    if (!recurring && body.date < businessToday()) throw new Refused(400, 'calendar.closure_past');
    const list = recurring ? (db.recurringClosures ??= []) : (db.storeClosures ??= []);
    if (list.some((c) => c.date === body.date)) throw new Refused(409, 'calendar.already_closed');
    list.push({ date: body.date, reason: body.reason.trim() });
    audit(user.full_name, recurring ? 'store.recurring_closure_added' : 'store.closure_added', recurring ? 'store_recurring_closure' : 'store_closure', body.date, body.reason);
    const hit = (iso: string) => (recurring ? businessToday(new Date(iso)).slice(5) : businessToday(new Date(iso))) === body.date;
    return json({ closure: body, affected_bookings: closedDayBookings().filter((b) => (b.on_pickup && hit(b.pickup_at)) || (b.on_due && hit(b.due_at))) }, 201);
  }),
  del('/admin/store-calendar/:kind/:date', async ({ params, request }) => {
    const { user } = requirePerm('policy.manage');
    const { reason } = await request.json() as { reason: string };
    if (!reason?.trim()) throw new Refused(400, 'validation_failed');
    const recurring = params.kind === 'recurring-closures';
    const list = recurring ? (db.recurringClosures ??= []) : (db.storeClosures ??= []);
    const i = list.findIndex((c) => c.date === params.date);
    if (i < 0) throw new Refused(404, 'calendar.not_closed');
    list.splice(i, 1);
    audit(user.full_name, recurring ? 'store.recurring_closure_removed' : 'store.closure_removed', recurring ? 'store_recurring_closure' : 'store_closure', String(params.date), reason);
    return new HttpResponse(null, { status: 204 });
  }),
  get('/admin/promotions', () => { requirePerm('promotion.manage'); return json(db.campaigns); }),
  post('/admin/promotions', async ({ request }) => {
    requirePerm('promotion.manage');
    const created = { ...(await request.json() as (typeof db.campaigns)[number]), id: `p${Date.now()}`, used: 0 };
    db.campaigns.unshift(created);
    return json(created, 201);
  }),
  put('/admin/promotions/:id', async ({ params, request }) => {
    requirePerm('promotion.manage');
    const c = db.campaigns.find((x) => x.id === params.id);
    if (!c) return fail(404, 'storage.not_found');
    Object.assign(c, await request.json());
    return json(c);
  }),
];


