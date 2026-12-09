import { api } from './client';
import type {
  AdminBundle, AdminItem, AdminUser, Asset, AssetAction, AssetHistoryEntry, AssetStatus, AuditEvent, Availability, BookingDetail, ClosureRequest, ClosureReview, ClosureState, Complaint, ComplaintInput, ContactNote, ContactOutcome,
  BookingInput, BookingStatus, BookingSummary, Bucket, Campaign, CancellationPreview, Category, Condition, Dashboard, DeliveryFault, DeliveryStatus,
  DeliveryTask, FeeAssessment, FeeKind, FollowUp, LegMode,
  FreightRow, FulfillmentOptions, LoginResult, MFAEnrollment, Modification, ModificationInput, Money, OfferingDetail, OfferingKind, OfferingPage, OpsAlerts, OpsOverview, Page,
  PaymentChannel, PaymentMethod, PaymentPurpose, PaymentSession, PermissionMatrix, PolicyDocument, Profile, ProfileReview, PublicPolicy, Quote, RentalPackage, RentalTerms, Role, ScheduleEvent, Session, StoreCalendar, StoreCalendarAdmin, ClosedDayBooking, StoreClosure, CounterBookingInput, CounterCustomer,
  StoreInfo, SupportRequest, SupportTopic, User,
  CashFlow, ManualRevenueInput, Reconciliation, ReconciliationReport, ReportGroup, RevenueEntry, RevenueQuery, RevenueReportRow, RevenueYear,
  TaxProfile, TaxProfileInput, Transaction, TxnKind,
} from './types';

// Accounts and access.
export const authApi = {
  me: () => api<Session>('/auth/me'),
  register: (email: string, password: string) => api<void>('/auth/register', { method: 'POST', body: { email, password } }),
  verifyEmail: (token: string) => api<void>('/auth/verify-email', { method: 'POST', body: { token } }),
  resendVerification: (email: string) => api<void>('/auth/verify-email/resend', { method: 'POST', body: { email } }),
  login: (email: string, password: string) => api<LoginResult>('/auth/login', { method: 'POST', body: { email, password } }),
  loginEnroll: (challenge: string) => api<MFAEnrollment>('/auth/login/mfa/enroll', { method: 'POST', body: { challenge } }),
  loginMFA: (challenge: string, code: string) => api<Session>('/auth/login/mfa', { method: 'POST', body: { challenge, code } }),
  logout: () => api<void>('/auth/logout', { method: 'POST' }),
  changePassword: (current_password: string, new_password: string) =>
    api<void>('/auth/password', { method: 'POST', body: { current_password, new_password } }),
  requestReset: (email: string) => api<void>('/auth/password-reset', { method: 'POST', body: { email } }),
  confirmReset: (token: string, new_password: string) =>
    api<void>('/auth/password-reset/confirm', { method: 'POST', body: { token, new_password } }),
  mfaSetup: () => api<MFAEnrollment>('/auth/mfa/setup', { method: 'POST' }),
  mfaConfirm: (code: string) => api<{ recovery_codes: string[] }>('/auth/mfa/setup/confirm', { method: 'POST', body: { code } }),
  mfaDisable: (code: string) => api<void>('/auth/mfa/disable', { method: 'POST', body: { code } }),
  mfaRecoveryCodes: (password: string, code: string) =>
    api<{ recovery_codes: string[] }>('/auth/mfa/recovery-codes', { method: 'POST', body: { password, code } }),
};

export const accessApi = {
  user: (id: string) => api<User>(`/admin/users/${encodeURIComponent(id)}`),
  grantRole: (id: string, role: Role, reason: string) =>
    api<void>(`/admin/users/${encodeURIComponent(id)}/roles/${role}`, { method: 'PUT', body: { reason } }),
  revokeRole: (id: string, role: Role, reason: string) =>
    api<void>(`/admin/users/${encodeURIComponent(id)}/roles/${role}`, { method: 'DELETE', body: { reason } }),
  lock: (id: string, reason: string) => api<void>(`/admin/users/${encodeURIComponent(id)}/lock`, { method: 'POST', body: { reason } }),
  unlock: (id: string, reason: string) => api<void>(`/admin/users/${encodeURIComponent(id)}/unlock`, { method: 'POST', body: { reason } }),
  resetMFA: (id: string, reason: string) =>
    api<void>(`/admin/users/${encodeURIComponent(id)}/mfa-reset`, { method: 'POST', body: { reason } }),
  matrix: () => api<PermissionMatrix>('/admin/permission-matrix'),
  publishMatrix: (body: PermissionMatrix & { reason: string }) =>
    api<PermissionMatrix>('/admin/permission-matrix', { method: 'POST', body }),
};

// The storefront, booking, operations and admin API. web/API_CONTRACT.md lists
// what it serves and the parts that wait on an outside provider.

export interface OfferingQuery {
  q?: string;
  category?: string;
  kind?: OfferingKind | '';
  size?: string;
  color?: string;
  sort?: string;
  page?: number;
  page_size?: number;
}

export const catalogApi = {
  categories: () => api<Category[]>('/catalog/categories'),
  packages: () => api<RentalPackage[]>('/catalog/packages'),
  offerings: (query: OfferingQuery) => api<OfferingPage>('/catalog/offerings', { query: { ...query } }),
  offering: (kind: string, slug: string) => api<OfferingDetail>(`/catalog/offerings/${kind}/${encodeURIComponent(slug)}`),
};

export const storeApi = {
  info: () => api<StoreInfo>('/store/info'),
  calendar: (from: string, to: string, outbound: LegMode = 'STORE') => api<StoreCalendar>('/store/calendar', { query: { from, to, outbound } }),
  fulfillment: () => api<FulfillmentOptions>('/store/fulfillment-options'),
  policy: () => api<PublicPolicy>('/policies/public'),
  terms: () => api<{ terms: RentalTerms | null }>('/policies/terms'),
};

export interface BookingQuery {
  q?: string;
  status?: BookingStatus | '';
  from?: string;
  to?: string;
  page?: number;
  page_size?: number;
}

export interface HandoverInput {
  checklist_completed: boolean;
  delivered: { asset_id: string; preexisting_issues: string }[];
}

export interface InspectionInput {
  asset_id: string;
  conditions: Condition[];
  notes: string;
  evidence: string[];
}

export interface FeeInput {
  asset_id: string;
  kind: FeeKind;
  /** Ignored for REDELIVERY: the booking's zone fee applies. */
  amount: Money;
  basis: string;
  evidence: string[];
  confirmed_new_damage: boolean;
}

export interface PaymentInput {
  idempotency_key: string;
  method: PaymentMethod;
  portions: { bucket: Bucket; amount: Money }[];
  /** Pays the increase of a quoted change; covering it confirms the change. */
  modification_ref?: string;
}

export interface RefundPayoutInput {
  method: 'CASH' | 'BANK_TRANSFER';
  reference: string;
  paid_at: string;
}

const booking = (id: string) => `/bookings/${encodeURIComponent(id)}`;

export const bookingApi = {
  availability: (body: BookingInput) => api<Availability>('/availability', { method: 'POST', body }),
  quote: (body: BookingInput) => api<Quote>('/quotes', { method: 'POST', body }),
  place: (body: BookingInput & { request_key: string }) => api<BookingDetail>('/bookings', { method: 'POST', body }),
  mine: (query: { scope: 'active' | 'history'; page: number; page_size: number }) =>
    api<Page<BookingSummary>>('/me/bookings', { query: { ...query } }),
  list: (query: BookingQuery) => api<Page<BookingSummary>>('/bookings', { query: { ...query } }),
  get: (id: string) => api<BookingDetail>(booking(id)),
  cancellationPreview: (id: string, reason?: 'NO_SHOW' | 'STAFF_DECISION') =>
    api<CancellationPreview>(`${booking(id)}/cancellation-preview`, { query: { reason } }),
  cancel: (id: string, reason: 'CUSTOMER_REQUEST' | 'NO_SHOW' | 'STAFF_DECISION', note: string) =>
    api<BookingDetail>(`${booking(id)}/cancel`, { method: 'POST', body: { reason, note } }),
  /** `reason` is required when staff move the booking. */
  reschedule: (id: string, pickup_date: string, slot_id: string, reason?: string) =>
    api<BookingDetail>(`${booking(id)}/reschedule`, { method: 'POST', body: { pickup_date, slot_id, ...(reason ? { reason } : {}) } }),
  replaceAsset: (id: string, allocationId: string, reason: string) =>
    api<BookingDetail>(`${booking(id)}/allocations/${encodeURIComponent(allocationId)}/replace`, { method: 'POST', body: { reason } }),
  noteContact: (id: string, outcome: ContactOutcome, note: string) =>
    api<ContactNote>(`${booking(id)}/contact-notes`, { method: 'POST', body: { outcome, note } }),
  confirm: (id: string) => api<BookingDetail>(`${booking(id)}/confirm`, { method: 'POST' }),
  startPreparation: (id: string) => api<BookingDetail>(`${booking(id)}/start-preparation`, { method: 'POST' }),
  handover: (id: string, body: HandoverInput) => api<BookingDetail>(`${booking(id)}/handover`, { method: 'POST', body }),
  recordReturn: (id: string, asset_ids: string[]) => api<BookingDetail>(`${booking(id)}/returns`, { method: 'POST', body: { asset_ids } }),
  reportMissing: (id: string, asset_id: string) => api<BookingDetail>(`${booking(id)}/report-missing`, { method: 'POST', body: { asset_id } }),
  confirmLost: (id: string, asset_id: string, reason: string) =>
    api<BookingDetail>(`${booking(id)}/confirm-lost`, { method: 'POST', body: { asset_id, reason } }),
  inspect: (id: string, body: InspectionInput) => api<BookingDetail>(`${booking(id)}/inspections`, { method: 'POST', body }),
  proposeFee: (id: string, body: FeeInput) => api<FeeAssessment>(`${booking(id)}/fees`, { method: 'POST', body }),
  recordPayment: (id: string, body: PaymentInput) => api<BookingDetail>(`${booking(id)}/payments`, { method: 'POST', body }),
  decideFee: (id: string, feeId: string, decision: 'APPROVE' | 'REJECT' | 'WAIVE', note: string) =>
    api<BookingDetail>(`${booking(id)}/fees/${encodeURIComponent(feeId)}/decision`, { method: 'POST', body: { decision, note } }),
  approveRefund: (id: string, refundId: string) =>
    api<BookingDetail>(`${booking(id)}/refunds/${encodeURIComponent(refundId)}/approve`, { method: 'POST' }),
  rejectRefund: (id: string, refundId: string, note: string) =>
    api<BookingDetail>(`${booking(id)}/refunds/${encodeURIComponent(refundId)}/reject`, { method: 'POST', body: { note } }),
  payoutRefund: (id: string, refundId: string, body: RefundPayoutInput) =>
    api<BookingDetail>(`${booking(id)}/refunds/${encodeURIComponent(refundId)}/payout`, { method: 'POST', body }),
  settle: (id: string) => api<BookingDetail>(`${booking(id)}/settle`, { method: 'POST' }),
  complete: (id: string) => api<BookingDetail>(`${booking(id)}/complete`, { method: 'POST' }),
};

const modification = (id: string) => `/modifications/${encodeURIComponent(id)}`;

export const modificationApi = {
  request: (bookingId: string, body: ModificationInput) => api<Modification>(`${booking(bookingId)}/modifications`, { method: 'POST', body }),
  history: (bookingId: string, query: { page: number; page_size: number }) =>
    api<Page<Modification>>(`${booking(bookingId)}/modifications`, { query: { ...query } }),
  quote: (id: string) => api<Modification>(`${modification(id)}/quote`, { method: 'POST' }),
  confirm: (id: string) => api<Modification>(`${modification(id)}/confirm`, { method: 'POST' }),
  reject: (id: string, note: string) => api<Modification>(`${modification(id)}/reject`, { method: 'POST', body: { note } }),
  cancel: (id: string, note: string) => api<Modification>(`${modification(id)}/cancel`, { method: 'POST', body: { note } }),
};

export const paymentApi = {
  createSession: (bookingId: string, body: { purpose: PaymentPurpose; channel: PaymentChannel; idempotency_key: string }) =>
    api<PaymentSession>(`${booking(bookingId)}/payment-sessions`, { method: 'POST', body }),
  session: (id: string) => api<PaymentSession>(`/payment-sessions/${encodeURIComponent(id)}`),
};

export interface DeliveryEventInput {
  status: DeliveryStatus;
  fault?: DeliveryFault;
  gave_up?: boolean;
  reason: string;
  evidence?: string;
  at?: string;
}

export interface CloseShipmentInput {
  follow_up: FollowUp;
  reason: string;
  date?: string;
  window_id?: string;
}

const task = (id: string) => `/delivery/tasks/${encodeURIComponent(id)}`;

// Delivery in manual mode (decision D43): staff book each shipment in the
// carrier's app and record here what happens to it.
export const deliveryApi = {
  ofBooking: (bookingId: string) => api<{ items: DeliveryTask[] }>(`${booking(bookingId)}/deliveries`),
  board: (query: { open: boolean; to_book?: boolean; page: number; page_size: number }) => api<Page<DeliveryTask>>('/delivery/tasks', { query: { ...query } }),
  /** Items of the parcel the carrier lost or damaged (T05). */
  recordItems: (id: string, body: { outcome: 'LOST' | 'DAMAGED'; asset_ids: string[]; reason: string }) =>
    api<DeliveryTask>(`${task(id)}/items`, { method: 'POST', body }),
  finalFee: (id: string, amount: Money) => api<DeliveryTask>(`${task(id)}/final-fee`, { method: 'POST', body: { amount } }),
  recordShipment: (id: string, shipment_code: string) => api<DeliveryTask>(`${task(id)}/shipment`, { method: 'POST', body: { shipment_code } }),
  markReady: (id: string) => api<DeliveryTask>(`${task(id)}/ready`, { method: 'POST' }),
  recordEvent: (id: string, body: DeliveryEventInput) => api<DeliveryTask>(`${task(id)}/events`, { method: 'POST', body }),
  classify: (id: string, attempt_id: string, fault: DeliveryFault, reason: string) =>
    api<DeliveryTask>(`${task(id)}/classify`, { method: 'POST', body: { attempt_id, fault, reason } }),
  confirmCancelled: (id: string) => api<DeliveryTask>(`${task(id)}/cancellation-confirmed`, { method: 'POST' }),
  receive: (id: string) => api<DeliveryTask>(`${task(id)}/received`, { method: 'POST' }),
  close: (id: string, body: CloseShipmentInput) => api<DeliveryTask>(`${task(id)}/close`, { method: 'POST', body }),
  collect: (id: string) => api<DeliveryTask>(`${task(id)}/collected`, { method: 'POST' }),
};

const complaint = (id: string) => `/delivery-complaints/${encodeURIComponent(id)}`;

export const complaintApi = {
  raise: (bookingId: string, body: ComplaintInput) => api<BookingDetail>(`${booking(bookingId)}/delivery-complaints`, { method: 'POST', body }),
  queue: () => api<{ items: (Complaint & { booking: BookingSummary })[] }>('/delivery-complaints'),
  /** Wrong or damaged items need the collection window. */
  accept: (id: string, body: { fault: DeliveryFault; note: string; collection_date?: string; collection_window_id?: string }) =>
    api<BookingDetail>(`${complaint(id)}/accept`, { method: 'POST', body }),
  reject: (id: string, note: string) => api<BookingDetail>(`${complaint(id)}/reject`, { method: 'POST', body: { note } }),
  replace: (id: string, body: { note: string; shipment_code: string; date: string; window_id: string }) =>
    api<BookingDetail>(`${complaint(id)}/replace`, { method: 'POST', body }),
  refund: (id: string, note: string) => api<BookingDetail>(`${complaint(id)}/refund`, { method: 'POST', body: { note } }),
  /** A private photo; only the uploader may attach it. */
  uploadEvidence: (file: File) => api<{ name: string; url: string }>('/evidence', { method: 'POST', file }),
};

export const opsApi = {
  overview: () => api<OpsOverview>('/ops/overview'),
  schedule: (from: string, to: string) => api<ScheduleEvent[]>('/ops/schedule', { query: { from, to } }),
  alerts: () => api<OpsAlerts>('/ops/alerts'),
  /** D54: booking at the counter for a walk-in customer (booking.create_any). */
  findCustomers: (query: { email?: string; phone?: string }) => api<{ items: CounterCustomer[] }>('/ops/customers', { query }),
  createCustomer: (body: { email: string; full_name: string; phone: string }) => api<CounterCustomer>('/ops/customers', { method: 'POST', body }),
  counterCalendar: (from: string, to: string) => api<StoreCalendar>('/ops/counter-calendar', { query: { from, to, outbound: 'STORE' } }),
  counterQuote: (body: CounterBookingInput) => api<Quote>('/ops/quotes', { method: 'POST', body }),
  placeCounterBooking: (body: CounterBookingInput) => api<BookingDetail>('/ops/bookings', { method: 'POST', body }),
};

export interface AssetQuery {
  q?: string;
  status?: AssetStatus | '';
  page?: number;
  page_size?: number;
}

export const inventoryApi = {
  assets: (query: AssetQuery) => api<Page<Asset>>('/inventory/assets', { query: { ...query } }),
  history: (id: string) => api<AssetHistoryEntry[]>(`/inventory/assets/${encodeURIComponent(id)}/history`),
  changeStatus: (id: string, body: { action: AssetAction; reason: string; checklist_completed: boolean }) =>
    api<Asset>(`/inventory/assets/${encodeURIComponent(id)}/status`, { method: 'POST', body }),
  register: (code: string, variant_id: string) => api<Asset>('/inventory/assets', { method: 'POST', body: { code, variant_id } }),
};

export const accountApi = {
  profile: () => api<Profile>('/me/profile'),
  saveProfile: (body: Pick<Profile, 'full_name' | 'phone'>) => api<Profile>('/me/profile', { method: 'PUT', body }),
  supportRequests: () => api<SupportRequest[]>('/me/support-requests'),
  createSupportRequest: (body: { topic: SupportTopic; subject: string; booking_code: string; message: string }) =>
    api<SupportRequest>('/me/support-requests', { method: 'POST', body }),
  closure: () => api<ClosureState>('/me/account-closure'),
  requestClosure: () => api<ClosureRequest>('/me/account-closure', { method: 'POST' }),
  cancelClosure: () => api<void>('/me/account-closure/cancel', { method: 'POST' }),
  /** A file download; the browser sends the session cookie. */
  exportUrl: () => `${import.meta.env.VITE_API_BASE_URL ?? ''}/api/v1/me/data-export`,
};

export const supportApi = {
  list: () => api<SupportRequest[]>('/support-requests'),
  reply: (id: string, body: { message: string; resolve: boolean }) =>
    api<SupportRequest>(`/support-requests/${encodeURIComponent(id)}/replies`, { method: 'POST', body }),
};

export interface AuditQuery {
  q?: string;
  result?: string;
  page?: number;
  page_size?: number;
}

export type ItemInput = Omit<AdminItem, 'id' | 'version' | 'asset_count'>;
export type BundleInput = Omit<AdminBundle, 'id' | 'version'>;

export const adminApi = {
  dashboard: (range_days: number) => api<Dashboard>('/admin/dashboard', { query: { range_days } }),
  users: (query: { q?: string; role?: string; page?: number; page_size?: number }) =>
    api<Page<AdminUser>>('/admin/users', { query: { ...query } }),
  profileRetention: (query: { page?: number; page_size?: number }) =>
    api<Page<ProfileReview>>('/admin/profile-retention', { query: { ...query } }),
  eraseProfile: (id: string, reason: string) =>
    api<void>(`/admin/users/${encodeURIComponent(id)}/profile-erase`, { method: 'POST', body: { reason } }),
  closures: () => api<{ items: ClosureReview[] }>('/admin/account-closures'),
  completeClosure: (id: string, reason: string) =>
    api<void>(`/admin/account-closures/${encodeURIComponent(id)}/complete`, { method: 'POST', body: { reason } }),
  rejectClosure: (id: string, reason: string) =>
    api<void>(`/admin/account-closures/${encodeURIComponent(id)}/reject`, { method: 'POST', body: { reason } }),
  publishTerms: (body: RentalTerms & { reason: string }) => api<RentalTerms>('/admin/terms', { method: 'POST', body }),
  audit: (query: AuditQuery) => api<Page<AuditEvent>>('/admin/audit-events', { query: { ...query } }),
  items: () => api<AdminItem[]>('/admin/catalog/items'),
  saveItem: (id: string | null, body: ItemInput) =>
    id ? api<AdminItem>(`/admin/catalog/items/${id}`, { method: 'PUT', body }) : api<AdminItem>('/admin/catalog/items', { method: 'POST', body }),
  uploadImage: (file: File) => api<{ url: string }>('/admin/media/images', { method: 'POST', file }),
  bundles: () => api<AdminBundle[]>('/admin/catalog/bundles'),
  saveBundle: (id: string | null, body: BundleInput) =>
    id ? api<AdminBundle>(`/admin/catalog/bundles/${id}`, { method: 'PUT', body }) : api<AdminBundle>('/admin/catalog/bundles', { method: 'POST', body }),
  saveCategory: (id: string | null, body: { name: string; slug: string }) =>
    id ? api<Category>(`/admin/catalog/categories/${id}`, { method: 'PUT', body }) : api<Category>('/admin/catalog/categories', { method: 'POST', body }),
  savePackage: (id: string | null, body: { code: string; label: string; duration_hours: number; status: string }) =>
    id ? api<RentalPackage>(`/admin/catalog/packages/${id}`, { method: 'PUT', body }) : api<RentalPackage>('/admin/catalog/packages', { method: 'POST', body }),
  policy: () => api<PolicyDocument>('/admin/policies/active'),
  publishPolicy: (body: { policy: PolicyDocument; reason: string }) => api<PolicyDocument>('/admin/policies', { method: 'POST', body }),
  /** T11: the store calendar page; closures are added and removed here. */
  storeCalendar: () => api<StoreCalendarAdmin>('/admin/store-calendar'),
  addClosure: (recurring: boolean, body: StoreClosure) =>
    api<{ closure: StoreClosure; affected_bookings: ClosedDayBooking[] }>(
      recurring ? '/admin/store-calendar/recurring-closures' : '/admin/store-calendar/closures', { method: 'POST', body }),
  removeClosure: (recurring: boolean, date: string, reason: string) =>
    api<void>(`/admin/store-calendar/${recurring ? 'recurring-closures' : 'closures'}/${encodeURIComponent(date)}`, { method: 'DELETE', body: { reason } }),
  campaigns: () => api<Campaign[]>('/admin/promotions'),
  saveCampaign: (id: string | null, body: Omit<Campaign, 'id' | 'used'>) =>
    id ? api<Campaign>(`/admin/promotions/${id}`, { method: 'PUT', body }) : api<Campaign>('/admin/promotions', { method: 'POST', body }),
};

/** Decision D41: the tax profile, the revenue ledger and the finance reports. */
export const revenueApi = {
  profiles: () => api<{ items: TaxProfile[] }>('/admin/tax/profiles'),
  addProfile: (body: TaxProfileInput) => api<TaxProfile>('/admin/tax/profiles', { method: 'POST', body }),
  year: (year?: number) => api<RevenueYear>('/admin/revenue/year', { query: { year } }),
  report: (query: { from: string; to: string; group: ReportGroup }) =>
    api<{ group: ReportGroup; rows: RevenueReportRow[] }>('/admin/revenue/report', { query: { ...query } }),
  entries: (query: RevenueQuery) => api<Page<RevenueEntry>>('/admin/revenue/entries', { query: { ...query } }),
  /** A plain link: the browser downloads the CSV with the session cookie. */
  exportURL: (query: RevenueQuery) => {
    const params = new URLSearchParams();
    for (const [k, v] of Object.entries(query)) if (v !== undefined && v !== '') params.set(k, String(v));
    return `${import.meta.env.VITE_API_BASE_URL ?? ''}/api/v1/admin/revenue/entries.csv?${params}`;
  },
  addEntry: (body: ManualRevenueInput) => api<RevenueEntry>('/admin/revenue/entries', { method: 'POST', body }),
  reverseEntry: (id: string, reason: string) =>
    api<RevenueEntry>(`/admin/revenue/entries/${encodeURIComponent(id)}/reverse`, { method: 'POST', body: { reason } }),
  cashFlow: (query: { from: string; to: string }) => api<CashFlow>('/admin/finance/cash-flow', { query: { ...query } }),
  reconciliation: (query: { from: string; to: string }) =>
    api<ReconciliationReport>('/admin/finance/reconciliation', { query: { ...query } }),
  freight: (query: { from: string; to: string }) =>
    api<{ items: FreightRow[]; flagged: number; store_cost: Money }>('/admin/finance/freight', { query: { ...query } }),
  transactions: (query: { from: string; to: string; kind?: TxnKind | ''; reconciled?: 'true' | 'false' | ''; page?: number; page_size?: number }) =>
    api<Page<Transaction>>('/admin/finance/transactions', { query: { ...query } }),
  reconcile: (kind: TxnKind, id: string, body: { statement_ref: string; note: string }) =>
    api<Reconciliation>(`/admin/finance/transactions/${kind.toLowerCase()}/${encodeURIComponent(id)}/reconcile`, { method: 'POST', body }),
  revokeReconciliation: (id: string, reason: string) =>
    api<void>(`/admin/finance/reconciliations/${encodeURIComponent(id)}/revoke`, { method: 'POST', body: { reason } }),
};
