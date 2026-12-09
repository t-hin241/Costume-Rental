// Wire types of internal/httpapi. Enum values mirror the Go domain packages
// exactly.

export type Role = 'customer' | 'rental_staff' | 'inventory_manager' | 'finance' | 'admin';

export type Permission = string;

export interface Session {
  status: 'authenticated';
  user_id: string;
  roles: Role[];
  permissions: Permission[];
  mfa: boolean;
  expires_at: string;
  recovery_codes?: string[];
}

export interface LoginChallenge {
  status: 'mfa_required' | 'mfa_enrollment_required';
  challenge: string;
  expires_at: string;
}

export type LoginResult = Session | LoginChallenge;

export interface MFAEnrollment {
  secret: string;
  otpauth_uri: string;
}

/** CLOSED: closed at the customer's request (D50); it can never sign in again. */
export type UserStatus = 'ACTIVE' | 'LOCKED' | 'CLOSED';

export interface User {
  id: string;
  email: string;
  status: UserStatus;
  roles: Role[];
  created_at: string;
}

export interface PermissionMatrix {
  version: string;
  matrix: Record<Role, Permission[]>;
}

// ---- CONTRACT: shared ----

/** Whole VND amounts; the currency is always explicit. */
export interface Money {
  amount: number;
  currency: 'VND';
}

export interface Page<T> {
  items: T[];
  page: number;
  page_size: number;
  total: number;
}

export type CatalogStatus = 'DRAFT' | 'ACTIVE' | 'ARCHIVED';
export type OfferingKind = 'ITEM' | 'BUNDLE';
export type LegMode = 'STORE' | 'COURIER';

export interface Image {
  url: string;
  alt: string;
}

export interface Category {
  id: string;
  slug: string;
  name: string;
  image: Image | null;
  offering_count: number;
}

export interface RentalPackage {
  id: string;
  code: string;
  label: string;
  duration_hours: number;
  status: CatalogStatus;
}

export interface Variant {
  id: string;
  sku: string;
  size: string;
  color: string;
  status: CatalogStatus;
}

export interface OfferingCard {
  id: string;
  kind: OfferingKind;
  slug: string;
  name: string;
  categories: Pick<Category, 'id' | 'slug' | 'name'>[];
  images: Image[];
  from_price: Money;
  from_package_label: string;
  sizes: string[];
  colors: string[];
  component_count: number;
}

export interface BundleComponent {
  key: string;
  item_name: string;
  quantity: number;
  options: Variant[];
}

export interface PackagePrice {
  package: RentalPackage;
  price: Money;
}

export interface OfferingDetail extends OfferingCard {
  description: string;
  variants: Variant[];
  components: BundleComponent[];
  prices: PackagePrice[];
  security_deposit: Money;
}

export interface CatalogFacets {
  sizes: string[];
  colors: string[];
}

export interface OfferingPage extends Page<OfferingCard> {
  facets: CatalogFacets;
}

export interface StoreInfo {
  name: string;
  address: string;
  phone: string;
  email: string;
  hours: string;
  online_payment_available: boolean;
  payment_methods: PaymentMethod[];
  payment_channels: PaymentChannel[];
  payment_instructions: string;
}

export interface StoreSlot {
  id: string;
  label: string;
}

export interface CalendarDay {
  date: string;
  open: boolean;
  reason: string | null;
  slots: StoreSlot[];
}

export interface StoreCalendar {
  timezone: string;
  min_date: string;
  max_date: string;
  days: CalendarDay[];
}

export interface FulfillmentOptions {
  outbound: LegMode[];
  return: LegMode[];
  zones: { id: string; name: string; wards: { code: string; name: string }[]; outbound_fee: Money; return_fee: Money; redelivery_fee: Money }[];
}

export type DeliveryDirection = 'OUTBOUND' | 'RETURN';
export type DeliveryStatus =
  | 'PENDING_CREATION' | 'CREATED' | 'READY_FOR_PICKUP' | 'PICKED_UP' | 'IN_TRANSIT' | 'DELIVERED'
  | 'SCHEDULED' | 'COURIER_ASSIGNED' | 'PICKUP_CONFIRMED' | 'RECEIVED_AT_STORE'
  | 'CREATION_FAILED' | 'PICKUP_FAILED' | 'DELIVERY_FAILED' | 'RETURN_FAILED' | 'CANCEL_REQUESTED' | 'CANCELLED'
  | 'LOST' | 'DAMAGED' | 'MANUAL_REVIEW' | 'CLOSED_UNFULFILLED';
export type DeliveryFault = 'UNKNOWN' | 'CUSTOMER' | 'STORE' | 'CARRIER';
export type FollowUp = 'NEW_SHIPMENT' | 'AT_STORE' | 'END_BOOKING';
export type DeliveryAction = 'RECORD_SHIPMENT' | 'MARK_READY' | 'RECORD_EVENT' | 'CLASSIFY_ATTEMPT' | 'CLOSE' | 'RECEIVE' | 'CONFIRM_CANCELLED'
  /** T05: items the carrier lost or damaged, and the carrier's final fee. */
  | 'RECORD_ITEMS' | 'RECORD_FINAL_FEE';

export interface DeliveryAttempt {
  id: string;
  status: DeliveryStatus;
  at: string;
  fault: DeliveryFault;
  reason: string;
  classified: boolean;
}

/** One shipment of a booking. Staff fields are empty for the customer. */
export interface DeliveryTask {
  id: string;
  booking_id: string;
  booking_code: string;
  customer_name: string;
  direction: DeliveryDirection;
  status: DeliveryStatus;
  provider: string;
  shipment_code: string | null;
  window_from: string;
  window_until: string;
  expected_at: string | null;
  picked_up_at: string | null;
  delivered_at: string | null;
  received_at: string | null;
  customer_fee: Money;
  address: { recipient_name: string; phone: string; line: string; ward_code: string; ward_name: string };
  attempts: DeliveryAttempt[];
  gave_up_at: string | null;
  follow_up: FollowUp | null;
  closed_reason: string;
  replaces: string | null;
  replaced_by: string | null;
  failure_reason: string;
  actions: DeliveryAction[];
  can_collect_at_store: boolean;
  can_end_booking: boolean;
  awaiting_follow_up: boolean;
  /** Set on a free replacement (OUTBOUND) or collection (RETURN) for a delivery complaint. */
  complaint_id: string | null;
  /** Staff only (T05): carrier fees, a pickup due to be booked now, and the items the parcel carries. */
  carrier_fee_estimated: Money | null;
  carrier_fee_final: Money | null;
  to_book: boolean;
  items: { asset_id: string; asset_code: string; lost: boolean; damaged: boolean }[];
}

/** One shipment with a final carrier fee (T05, D48). */
export interface FreightRow {
  task_id: string;
  booking_id: string;
  booking_code: string;
  direction: DeliveryDirection;
  complaint_id: string | null;
  shipment_code: string | null;
  window_from: string;
  customer_fee: Money;
  estimated: Money | null;
  final: Money;
  /** Final less estimate; zero without an estimate. */
  variance: Money;
  within_tolerance: boolean;
  /** What the store bears: final less what the customer paid. */
  store_cost: Money;
}

export interface BookingLineInput {
  kind: OfferingKind;
  offering_id: string;
  variant_id?: string;
  selections?: Record<string, string>;
  quantity: number;
}

export interface DeliveryAddress {
  recipient_name: string;
  phone: string;
  line: string;
  ward_code: string;
}

export interface BookingInput {
  package_id: string;
  pickup_date: string;
  slot_id: string;
  outbound: LegMode;
  return: LegMode;
  lines: BookingLineInput[];
  address?: DeliveryAddress;
  coupon_code?: string;
  /** The rental terms version the customer ticked; required once terms are published (D50). */
  accepted_terms?: string;
}

/** The rental terms in force (D50); the text comes from the shop. */
export interface RentalTerms {
  version: string;
  title: string;
  body: string;
}

export type ClosureStatus = 'REQUESTED' | 'CANCELLED' | 'COMPLETED' | 'REJECTED';

export interface ClosureRequest {
  id: string;
  status: ClosureStatus;
  requested_at: string;
  decided_at: string | null;
  /** The admin's reason when rejected or completed. */
  note: string;
}

/** The customer's latest closure request and what would block a new one now. */
export interface ClosureState {
  request: ClosureRequest | null;
  blockers: RetentionBlocker[];
}

export interface ClosureReview extends ClosureRequest {
  user_id: string;
  email: string;
  full_name: string;
  blockers: RetentionBlocker[];
}

export interface Shortage {
  line_ref: string;
  label: string;
  requested: number;
  available: number;
}

export interface Availability {
  available: boolean;
  shortages: Shortage[];
  pickup_at: string;
  due_at: string;
}

export interface QuoteLine {
  label: string;
  quantity: number;
  list_rent: Money;
  discount: Money;
  rent: Money;
  security: Money;
}

export type ReservationTreatment = 'APPLIED_TO_RENT' | 'REFUNDED_AFTER_RETURN';

export interface Quote {
  lines: QuoteLine[];
  pickup_at: string;
  due_at: string;
  gross_rent: Money;
  discount_total: Money;
  rent_total: Money;
  reservation_deposit: Money;
  reservation_treatment: ReservationTreatment | null;
  security_total: Money;
  delivery_outbound_fee: Money;
  delivery_return_fee: Money;
  /** What must be received for the store to hold the schedule. */
  due_to_confirm: Money;
  /** Everything to be paid before the goods change hands. */
  due_before_handover: Money;
  /** Refundable part of due_before_handover. */
  refundable_total: Money;
  hold_minutes: number;
  policy_version: string;
}

export interface CancellationTier {
  min_notice_hours: number;
  fee_percent: number;
}

export interface LateFeeTier {
  up_to_hours: number;
  percent: number;
}

export interface PublicPolicy {
  version: string;
  hold_minutes: number;
  max_unpaid_holds: number;
  reservation: {
    kind: 'NONE' | 'FIXED' | 'RENT_PERCENT';
    amount: Money | null;
    rent_percent: number | null;
    treatment: ReservationTreatment;
  };
  cancellation: {
    tiers: CancellationTier[];
    no_show_after_hours: number;
    no_show_fee_percent: number;
  };
  late_fee: {
    grace_minutes: number;
    tiers: LateFeeTier[];
    extra_period_hours: number;
    extra_percent: number;
  };
  loss_verification_hours: number;
  reschedule_cutoff_hours: number;
  modification_cutoff_hours: number;
}

// ---- CONTRACT: bookings ----

export type BookingStatus =
  | 'PENDING_CONFIRMATION'
  | 'CONFIRMED'
  | 'PREPARING'
  | 'RENTED'
  | 'RETURN_INSPECTION'
  | 'COMPLETED'
  | 'CANCELLED'
  | 'EXPIRED';

export type PaymentState =
  | 'UNPAID'
  | 'PARTIALLY_PAID'
  | 'PAID'
  | 'REFUND_PENDING'
  | 'PARTIALLY_REFUNDED'
  | 'REFUNDED';

/** What the caller may do now, decided by the backend for this booking. */
export type BookingAction =
  | 'confirm'
  | 'start_preparation'
  | 'handover'
  | 'record_return'
  | 'report_missing'
  | 'confirm_lost'
  | 'inspect'
  | 'propose_fee'
  | 'record_payment'
  | 'settle'
  | 'complete'
  | 'cancel'
  | 'no_show'
  | 'reschedule'
  /** Ask to change size, bundle or package before handover. */
  | 'modify'
  /** Ask to extend a rented booking. */
  | 'extend'
  /** Staff: record reaching, or trying to reach, the customer. */
  | 'note_contact'
  /** Report a problem with a courier delivery, within the complaint window (D20). */
  | 'complain';

export type ComplaintKind = 'MISSING_ITEM' | 'WRONG_ITEM' | 'DAMAGED_ON_ARRIVAL';

export type ComplaintStatus = 'OPEN' | 'REJECTED' | 'ACCEPTED' | 'RESOLVED_REPLACEMENT' | 'RESOLVED_REFUND';

/** What staff may do with a complaint now, decided by the backend. */
export type ComplaintAction = 'accept' | 'reject' | 'replace' | 'refund';

/** A delivery complaint (decision D20). Evidence entries are URLs readable only by those allowed. */
export interface Complaint {
  id: string;
  booking_id: string;
  kind: ComplaintKind;
  status: ComplaintStatus;
  items: { asset_id: string; asset_code: string }[];
  description: string;
  evidence: string[];
  raised_by: 'CUSTOMER' | 'STAFF';
  raised_at: string;
  fault: DeliveryFault | null;
  decided_at: string | null;
  decision_note: string;
  credit: Money | null;
  shipments: { id: string; direction: DeliveryDirection; status: DeliveryStatus }[];
  actions: ComplaintAction[];
}

export interface ComplaintInput {
  kind: ComplaintKind;
  asset_ids: string[];
  description: string;
  /** Names returned by the evidence upload. */
  evidence: string[];
}

export interface CustomerRef {
  id: string;
  name: string;
  email: string;
  phone: string;
}

export interface BookingSummary {
  id: string;
  code: string;
  status: BookingStatus;
  payment_state: PaymentState;
  customer: CustomerRef;
  pickup_at: string;
  due_at: string;
  outbound: LegMode;
  return: LegMode;
  package_label: string;
  item_count: number;
  headline: string;
  image: Image | null;
  rent_total: Money;
  is_overdue: boolean;
  hold_expires_at: string | null;
  created_at: string;
}

/** A line's current choice, in the shape a change request sends it back. */
export interface LineChoice {
  variant_id: string;
  selections: Record<string, string>;
}

export interface BookingLine {
  id: string;
  kind: OfferingKind;
  /** The catalog entry whose sizes and options a change may choose. */
  offering_id: string;
  slug: string;
  choice: LineChoice;
  name: string;
  image: Image | null;
  selection: string;
  quantity: number;
  list_rent: Money;
  discount: Money;
  rent: Money;
  security: Money;
}

export type Condition =
  | 'NORMAL_WEAR'
  | 'ROUTINE_SOILING'
  | 'ABNORMAL_SOILING'
  | 'MINOR_REPAIRABLE'
  | 'MAJOR_REPAIRABLE'
  | 'IRREPARABLE'
  | 'NEEDS_VERIFICATION';

export type BookingItemState =
  | 'ALLOCATED'
  | 'WITH_CUSTOMER'
  | 'RETURNED'
  | 'MISSING_PENDING'
  | 'LOST';

export interface BookingItem {
  asset_id: string;
  asset_code: string;
  asset_status: AssetStatus;
  line_id: string;
  name: string;
  variant_label: string;
  state: BookingItemState;
  preexisting_issues: string;
  returned_at: string | null;
  conditions: Condition[];
  inspection_notes: string;
  /** Set when `actions` offers something for the allocated asset. */
  allocation_id: string | null;
  /** What the caller may do with this unit now, decided by the backend. */
  actions: ItemAction[];
}

/** `replace_asset`: swap the allocated asset for another ready one of the same size. */
export type ItemAction = 'replace_asset';

export type ContactOutcome = 'REACHED' | 'UNREACHABLE';

/** A staff note on reaching the customer; staff only. */
export interface ContactNote {
  id: string;
  outcome: ContactOutcome;
  note: string;
  actor: string;
  at: string;
}

export interface BookingTransition {
  action: string;
  to: BookingStatus;
  at: string;
  actor: string;
  note: string;
}

export type ChargeKind =
  | 'RENT'
  | 'SECURITY_DEPOSIT'
  | 'RESERVATION_DEPOSIT'
  | 'DELIVERY_FEE'
  | 'CANCELLATION_FEE'
  | 'LATE_FEE'
  | 'REDELIVERY_FEE'
  | 'CLEANING_FEE'
  | 'DAMAGE_FEE'
  | 'LOSS_FEE'
  | 'OTHER_FEE';

export type PaymentMethod = 'CASH' | 'BANK_TRANSFER' | 'GATEWAY';
export type PaymentChannel = 'ATM_CARD' | 'INTL_CARD' | 'E_WALLET' | 'BANK_QR';
export type PaymentPurpose = 'RESERVATION' | 'FULL';
export type PaymentStatus = 'PENDING' | 'SUCCEEDED' | 'FAILED' | 'EXPIRED';
export type RefundStatus = 'REQUESTED' | 'APPROVED' | 'REJECTED' | 'PROCESSING' | 'SUCCEEDED' | 'FAILED';
export type Bucket = 'RENTAL' | 'SECURITY' | 'RESERVATION';

/** An amount the customer may pay online now, worked out by the backend. */
export interface PaymentOption {
  purpose: PaymentPurpose;
  amount: Money;
}

/** One attempt on the gateway's hosted page. Only the server knows its result. */
export interface PaymentSession {
  id: string;
  booking_id: string;
  booking_code: string;
  purpose: PaymentPurpose;
  channel: PaymentChannel;
  amount: Money;
  status: PaymentStatus;
  checkout_url: string;
  expires_at: string;
}

export interface FinanceCharge {
  id: string;
  kind: ChargeKind;
  amount: Money;
  reversed: boolean;
  reason: string;
}

export interface FinancePayment {
  id: string;
  method: PaymentMethod;
  status: PaymentStatus;
  amount: Money;
  at: string;
}

export type RefundAction = 'approve' | 'reject' | 'payout';

export interface FinanceRefund {
  id: string;
  bucket: Bucket;
  status: RefundStatus;
  amount: Money;
  reason: string;
  at: string;
  /** What the caller may do with this refund now. */
  actions: RefundAction[];
}

export interface BookingFinance {
  payment_state: PaymentState;
  rent_total: Money;
  discount_total: Money;
  reservation_deposit: Money;
  reservation_treatment: ReservationTreatment | null;
  security_required: Money;
  security_held: Money;
  delivery_total: Money;
  fees_total: Money;
  paid_total: Money;
  refund_pending: Money;
  refunded_total: Money;
  outstanding: Money;
  charges: FinanceCharge[];
  payments: FinancePayment[];
  refunds: FinanceRefund[];
}

export type FeeKind =
  | 'LATE_RETURN'
  | 'CLEANING'
  | 'DAMAGE_REPAIR'
  | 'DAMAGE_REPLACEMENT'
  | 'LOST_ITEM'
  | 'REDELIVERY';

export type AssessmentStatus = 'PROPOSED' | 'APPROVED' | 'REJECTED' | 'DISPUTED' | 'WAIVED' | 'SUPERSEDED';

export type FeeAction = 'approve' | 'reject' | 'waive';

export interface FeeAssessment {
  id: string;
  kind: FeeKind;
  status: AssessmentStatus;
  amount: Money;
  asset_code: string;
  basis: string;
  created_at: string;
  /** What the caller may do with this fee now. */
  actions: FeeAction[];
}

export interface BookingDetail extends BookingSummary {
  handed_over_at: string | null;
  returned_at: string | null;
  policy_version: string;
  lines: BookingLine[];
  items: BookingItem[];
  transitions: BookingTransition[];
  finance: BookingFinance;
  fees: FeeAssessment[];
  actions: BookingAction[];
  payment_options: PaymentOption[];
  /** The change waiting for a decision, if any. */
  modification: Modification | null;
  /** Staff notes on reaching the customer, newest first; empty for customers. */
  contact_notes: ContactNote[];
  /** Delivery complaints, oldest first. */
  complaints: Complaint[];
  /** The rental terms accepted when booking (D50); null when none were published. */
  terms_version: string | null;
  terms_accepted_at: string | null;
}

export type ModificationStatus = 'REQUESTED' | 'QUOTED' | 'AWAITING_PAYMENT' | 'CONFIRMED' | 'REJECTED' | 'EXPIRED' | 'CANCELLED';

export type ChangeKind = 'SIZE_EXCHANGE' | 'BUNDLE_CHANGE' | 'PACKAGE_CHANGE' | 'EXTENSION';

/** What the caller may do with this change now, decided by the backend. */
export type ModificationAction = 'quote' | 'record_payment' | 'confirm' | 'reject' | 'cancel';

export interface ModificationLine {
  line_id: string;
  before: string;
  after: string;
  rent_before: Money;
  /** Null until the change is quoted. */
  rent_after: Money | null;
  security_before: Money;
  security_after: Money | null;
}

/** A change request (decisions D10, D14). Every amount comes from the backend. */
export interface Modification {
  id: string;
  booking_id: string;
  status: ModificationStatus;
  kinds: ChangeKind[];
  reason: string;
  store_fault: boolean;
  self_service: boolean;
  requested_by: string;
  created_at: string;
  package_before: string;
  package_after: string | null;
  due_at_before: string;
  due_at_after: string | null;
  lines: ModificationLine[];
  rent_before: Money;
  rent_after: Money | null;
  security_before: Money;
  security_after: Money | null;
  rent_delta: Money;
  security_delta: Money;
  /** The increase that must be paid before the change is confirmed. */
  required_payment: Money;
  paid: Money;
  /** What is still to collect, per bucket. */
  due_rent: Money;
  due_security: Money;
  hold_expires_at: string | null;
  quoted_at: string | null;
  decided_at: string | null;
  /** The store's reason, for a rejected change. */
  decision_note: string | null;
  actions: ModificationAction[];
}

export interface LineChangeInput {
  line_id: string;
  kind: OfferingKind;
  offering_id: string;
  variant_id?: string;
  selections?: Record<string, string>;
}

export interface ModificationInput {
  changes: LineChangeInput[];
  /** Changes the package of every line, or extends a rented booking. */
  package_id?: string;
  reason: string;
  /** Staff only. */
  store_fault?: boolean;
  /** Price and hold at once; nothing is recorded if that fails. */
  quote: boolean;
}

export interface CancellationPreview {
  fee_percent: number;
  fee: Money;
  refund: Money;
  owed: Money;
  basis: string;
}

// ---- CONTRACT: operations ----

export interface OpsCounters {
  pending_confirmation: number;
  to_prepare: number;
  handovers_today: number;
  returns_today: number;
  inspections_open: number;
  overdue: number;
  conflicts: number;
  /** Courier pickups due to be booked with the carrier now (T05). */
  returns_to_book: number;
  assets_blocked: number;
}

export interface OpsOverview {
  date: string;
  counters: OpsCounters;
  queue: BookingSummary[];
}

export type ScheduleEventKind = 'HANDOVER' | 'RETURN';

export interface ScheduleEvent {
  id: string;
  kind: ScheduleEventKind;
  at: string;
  mode: LegMode;
  booking: BookingSummary;
}

export interface OverdueAlert {
  booking: BookingSummary;
  overdue_hours: number;
  items_out: number;
  last_contact: ContactNote | null;
}

export interface EndangeredBooking {
  booking: BookingSummary;
  /** Set when `actions` lets the caller move this booking to another asset. */
  allocation_id: string | null;
  actions: ItemAction[];
  last_contact: ContactNote | null;
}

/** OVERDUE: a late return. LATE_DELIVERY: a late courier delivery needs the asset past its block (D42). */
export type ConflictKind = 'OVERDUE' | 'LATE_DELIVERY';

export interface ConflictAlert {
  kind: ConflictKind;
  overdue_booking: BookingSummary;
  asset_code: string;
  item_name: string;
  last_contact: ContactNote | null;
  endangered: EndangeredBooking[];
}

export interface OpsAlerts {
  overdue: OverdueAlert[];
  conflicts: ConflictAlert[];
}

// ---- CONTRACT: inventory ----

export type AssetStatus =
  | 'READY'
  | 'RENTED'
  | 'NEEDS_INSPECTION'
  | 'CLEANING'
  | 'REPAIR'
  | 'MISSING'
  | 'RETIRED';

export type AssetAction =
  | 'asset.pass_inspection'
  | 'asset.require_cleaning'
  | 'asset.complete_cleaning'
  | 'asset.send_to_repair'
  | 'asset.complete_repair'
  | 'asset.report_missing'
  | 'asset.record_found'
  | 'asset.retire';

export interface Asset {
  id: string;
  code: string;
  variant_id: string;
  sku: string;
  item_name: string;
  size: string;
  color: string;
  status: AssetStatus;
  note: string;
  booking_code: string | null;
  updated_at: string;
  actions: AssetAction[];
}

export interface AssetHistoryEntry {
  action: string;
  from: AssetStatus | null;
  to: AssetStatus;
  at: string;
  actor: string;
  reason: string;
}

// ---- CONTRACT: account ----

export interface Profile {
  email: string;
  full_name: string;
  phone: string;
}

export type SupportStatus = 'OPEN' | 'IN_PROGRESS' | 'RESOLVED';
export type SupportTopic = 'BOOKING' | 'PAYMENT' | 'PRODUCT' | 'DELIVERY' | 'OTHER';

export interface SupportMessage {
  from: 'CUSTOMER' | 'STAFF';
  author: string;
  body: string;
  at: string;
}

export interface SupportRequest {
  id: string;
  code: string;
  topic: SupportTopic;
  subject: string;
  status: SupportStatus;
  booking_code: string | null;
  customer_name: string;
  messages: SupportMessage[];
  created_at: string;
}

// ---- CONTRACT: admin ----

export interface DashboardKpi {
  key: 'bookings' | 'revenue' | 'customers' | 'active_rentals' | 'utilization' | 'overdue';
  value: number;
  /** Change from the previous period, in percent; null when not comparable. */
  change_percent: number | null;
}

export interface Dashboard {
  range_days: number;
  revenue_recognized_note: string;
  kpis: DashboardKpi[];
  revenue_series: { date: string; revenue: Money }[];
  bookings_by_status: { status: BookingStatus; count: number }[];
  inventory_by_status: { status: AssetStatus; count: number }[];
  top_offerings: { name: string; bookings: number; revenue: Money }[];
}

export interface AdminUser extends User {
  full_name: string;
  phone: string;
  mfa_enabled: boolean;
  last_seen_at: string | null;
}

/** Why a profile due for review must stay (decision D39). */
export type RetentionBlocker = 'OPEN_BOOKING' | 'MONEY_OPEN' | 'OPEN_FEE' | 'OPEN_SUPPORT' | 'RECENTLY_ACTIVE';

export interface ProfileReview {
  user_id: string;
  email: string;
  full_name: string;
  phone: string;
  last_activity_at: string;
  blockers: RetentionBlocker[];
}

export interface AdminItem {
  id: string;
  slug: string;
  name: string;
  category_ids: string[];
  description: string;
  images: Image[];
  status: CatalogStatus;
  individually_rentable: boolean;
  variants: Variant[];
  prices: { package_id: string; amount: Money }[];
  security_deposit: Money;
  daily_rate: Money;
  buffer_class: string;
  version: number;
  asset_count: number;
}

export interface AdminBundleComponent {
  key: string;
  item_id: string;
  item_name: string;
  quantity: number;
  options: string[];
}

export interface AdminBundle {
  id: string;
  slug: string;
  name: string;
  category_ids: string[];
  description: string;
  images: Image[];
  status: CatalogStatus;
  components: AdminBundleComponent[];
  prices: { package_id: string; amount: Money }[];
  deposit_override: Money | null;
  version: number;
}

export type AuditResult = 'SUCCESS' | 'DENIED' | 'FAILED';

export interface AuditEvent {
  id: string;
  occurred_at: string;
  actor: string;
  action: string;
  resource_type: string;
  resource_id: string;
  result: AuditResult;
  reason: string;
  changes: Record<string, string>;
}

/** D54: a customer account found or opened by staff at the counter; `phone` is masked in a lookup. */
export interface CounterCustomer {
  id: string;
  email: string;
  full_name: string;
  phone: string;
}

/** D54: a booking staff place for a customer at the counter. */
export interface CounterBookingInput extends BookingInput {
  customer_id: string;
  request_key?: string;
}

/** T11: one closure of the store; `date` is YYYY-MM-DD, or MM-DD for a yearly closure. */
export interface StoreClosure {
  date: string;
  reason: string;
}

/** T11: an open booking whose pickup or return falls on a closed day (D25: staff reschedule it). */
export interface ClosedDayBooking {
  id: string;
  code: string;
  status: BookingStatus;
  pickup_at: string;
  due_at: string;
  on_pickup: boolean;
  on_due: boolean;
}

/** T11: the store calendar page. Slots change only through cmd/policy; weekday 0 is Sunday. */
export interface StoreCalendarAdmin {
  timezone: string;
  slots: { kind: 'COUNTER' | 'DELIVERY'; weekday: number; id: string; start: string; end: string }[];
  closures: StoreClosure[];
  recurring_closures: StoreClosure[];
  affected_bookings: ClosedDayBooking[];
}

/** Field values are what rentals.Policy stores, in display-friendly units. */
export interface PolicyDocument {
  version: string;
  published_at: string;
  published_by: string;
  booking: {
    hold_minutes: number;
    min_lead_hours: number;
    max_advance_hours: number;
    max_lines_per_booking: number;
    max_quantity_per_line: number;
    max_unpaid_holds: number;
    reschedule_cutoff_hours: number;
  };
  confirmation: {
    mode: 'STAFF' | 'AUTO';
    funds: FundsRequirement;
    handover_funds: FundsRequirement;
  };
  reservation: PublicPolicy['reservation'];
  buffers: {
    default_preparation_hours: number;
    default_turnaround_hours: number;
    by_class: { class: string; preparation_hours: number; turnaround_hours: number }[];
  };
  cancellation: PublicPolicy['cancellation'];
  late_fee: PublicPolicy['late_fee'];
  loss_verification_hours: number;
  fee_approval_above: Money;
  modification: {
    self_service_cutoff_hours: number;
    self_service_size_changes: number;
    hold_minutes: number;
  };
}

export type FundsRequirement = 'NONE' | 'RESERVATION_DEPOSIT' | 'FULL_RENT' | 'FULL_RENT_AND_SECURITY';

export type CampaignType = 'LINE_DISCOUNT' | 'COUPON' | 'ORDER_DISCOUNT' | 'MEMBER_DISCOUNT';
export type CampaignStatus = 'DRAFT' | 'ACTIVE' | 'PAUSED' | 'ENDED';

export interface Campaign {
  id: string;
  code: string;
  name: string;
  type: CampaignType;
  status: CampaignStatus;
  value_type: 'PERCENT' | 'FIXED_AMOUNT';
  percent: number | null;
  amount: Money | null;
  valid_from: string;
  valid_until: string;
  combinable: boolean;
  used: number;
  usage_limit: number | null;
  /** Member discounts only (D60): completed bookings a customer needs. */
  min_completed_bookings: number | null;
}

// ---- CONTRACT: revenue and reconciliation (decision D41) ----
// The system computes no tax: it keeps the revenue ledger, watches the annual
// threshold and reconciles money with the statement.

export type RevenueCategory =
  | 'RENTAL_REVENUE' | 'DELIVERY_SERVICE' | 'CLEANING_SERVICE' | 'LATE_RETURN_CHARGE'
  | 'DAMAGE_CHARGE' | 'LOST_ITEM_COMPENSATION' | 'CANCELLATION_CHARGE' | 'OTHER_CHARGE';

export type RevenueSource = 'BOOKING' | 'MANUAL';
export type ThresholdLevel = 'BELOW' | 'WARNING' | 'EXCEEDED';
export type ReportGroup = 'day' | 'month' | 'quarter' | 'year';
export type TxnKind = 'PAYMENT' | 'REFUND';
export type RevenueMismatch = 'NOT_RECOGNISED' | 'OWED' | 'OVERPAID';

export interface TaxProfile {
  version: string;
  taxpayer_type: 'INDIVIDUAL_BUSINESS';
  annual_revenue_threshold: Money;
  threshold_effective_from: string;
  warning_percents: number[];
  effective_from: string;
  effective_until: string | null;
}

export interface TaxProfileInput {
  version: string;
  annual_revenue_threshold: Money;
  threshold_effective_from: string;
  warning_percents: number[];
  /** Business date the version applies from; only the first may be in the past. */
  effective_from: string;
}

export interface RevenueYear {
  year: number;
  has_profile: boolean;
  /** Ended bookings whose revenue is not recognised yet, any year. */
  pending_bookings: number;
  profile_version: string | null;
  list: Money | null;
  discount: Money | null;
  revenue: Money | null;
  threshold: Money | null;
  percent: number;
  level: ThresholdLevel;
  /** Highest warning mark reached; 0 below the first. */
  mark: number;
  marks: number[];
  by_category: { category: RevenueCategory; amount: Money }[];
}

export interface RevenueReportRow {
  /** First business day of the period. */
  period: string;
  category: RevenueCategory;
  entries: number;
  list: Money;
  discount: Money;
  net: Money;
}

export interface RevenueEntry {
  id: string;
  source: RevenueSource;
  booking_id: string | null;
  booking_code: string | null;
  category: RevenueCategory;
  list: Money;
  discount: Money;
  net: Money;
  recognized_at: string;
  profile_version: string;
  reverses: string | null;
  reason: string | null;
  channel: string | null;
  note: string | null;
  document_ref: string | null;
  recorded_by: string | null;
}

export interface RevenueQuery {
  from: string;
  to: string;
  category?: RevenueCategory | '';
  source?: RevenueSource | '';
  booking?: string;
  page?: number;
  page_size?: number;
}

export interface ManualRevenueInput {
  category: RevenueCategory;
  amount: Money;
  date: string;
  channel: string;
  note: string;
  document_ref: string;
}

export interface Movement {
  method: PaymentMethod;
  bucket: Bucket;
  count: number;
  amount: Money;
}

export interface CashFlow {
  received: Movement[];
  refunded: Movement[];
  position: {
    security_held: Money;
    reservation_held: Money;
    owed_ended: Money;
    owed_ended_bookings: number;
    due_open: Money;
    pending_refunds: Money;
    pending_payments: Money;
    overpaid: Money;
  };
}

export interface Reconciliation {
  id: string;
  statement_ref: string;
  note: string | null;
  by: string;
  at: string;
}

export interface Transaction {
  kind: TxnKind;
  id: string;
  booking_id: string;
  booking_code: string;
  method: PaymentMethod;
  reference: string | null;
  amount: Money;
  buckets: Bucket[];
  at: string;
  reconciliation: Reconciliation | null;
}

export interface Section<T> {
  items: T[];
  total: number;
}

export interface ReconciliationReport {
  recognised: Money;
  received: Money;
  refunded: Money;
  ended_bookings: number;
  mismatched: Section<{
    booking_id: string; booking_code: string; status: BookingStatus; ended_at: string;
    charged: Money; recognised: Money; covered: Money; mismatches: RevenueMismatch[];
  }>;
  unreconciled: Section<Transaction>;
  attention: Section<{ kind: TxnKind; id: string; booking_id: string; booking_code: string; amount: Money; status: string; reason: string | null; at: string }>;
  unrecognised: Section<{ booking_id: string; booking_code: string; ended_at: string }>;
  other_charges: Section<RevenueEntry>;
}
