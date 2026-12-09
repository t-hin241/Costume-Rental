import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '../../components/feedback';
import { catalogApi, opsApi, storeApi } from '../../lib/api/endpoints';
import type { BookingDetail, OfferingDetail, OfferingPage, Quote, StoreCalendar } from '../../lib/api/types';
import { businessToday } from '../../lib/format';
import Counter from './Counter';

afterEach(() => vi.restoreAllMocks());

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><Counter /></MemoryRouter></ToastProvider></QueryClientProvider>);
}

const customer = { id: 'u-1', email: 'khach@example.vn', full_name: 'Khách Vãng Lai', phone: '***678' };
const vnd = (amount: number) => ({ amount, currency: 'VND' as const });

function stubBookingStep() {
  vi.spyOn(catalogApi, 'packages').mockResolvedValue([{ id: 'p1', code: '1D', label: '1 ngày', duration_hours: 24, status: 'ACTIVE' }]);
  vi.spyOn(storeApi, 'terms').mockResolvedValue({ terms: { version: '2026-12', title: 'Điều khoản', body: '...' } });
  const today = businessToday();
  vi.spyOn(opsApi, 'counterCalendar').mockResolvedValue({
    timezone: 'Asia/Ho_Chi_Minh', min_date: today, max_date: today,
    days: [{ date: today, open: true, reason: null, slots: [{ id: 'afternoon', label: '14:00 đến 18:00' }] }],
  } as StoreCalendar);
  vi.spyOn(catalogApi, 'offerings').mockResolvedValue({ items: [{ id: 'i1', kind: 'ITEM', slug: 'ao', name: 'Áo dài' }], page: 1, page_size: 10, total: 1 } as unknown as OfferingPage);
  vi.spyOn(catalogApi, 'offering').mockResolvedValue({
    id: 'i1', kind: 'ITEM', slug: 'ao', name: 'Áo dài', components: [],
    variants: [{ id: 'v-m', sku: 'AO-M', size: 'M', color: '', status: 'ACTIVE' }],
  } as unknown as OfferingDetail);
  vi.spyOn(opsApi, 'counterQuote').mockResolvedValue({
    lines: [{ label: 'Áo dài (M)', quantity: 1, list_rent: vnd(200000), discount: vnd(0), rent: vnd(200000), security: vnd(500000) }],
    pickup_at: '', due_at: '', gross_rent: vnd(200000), discount_total: vnd(0), rent_total: vnd(200000), reservation_deposit: vnd(60000),
    reservation_treatment: 'APPLIED_TO_RENT', security_total: vnd(500000), delivery_outbound_fee: vnd(0), delivery_return_fee: vnd(0),
    due_to_confirm: vnd(60000), due_before_handover: vnd(700000), refundable_total: vnd(500000), hold_minutes: 60, policy_version: 'v',
  } as Quote);
  return today;
}

describe('Counter (D54)', () => {
  it('finds a customer by phone and moves on to the booking', async () => {
    const find = vi.spyOn(opsApi, 'findCustomers').mockResolvedValue({ items: [customer] });
    stubBookingStep();
    show();
    await userEvent.type(screen.getByLabelText(/Email hoặc số điện thoại/), '0912 345 678');
    await userEvent.click(screen.getByRole('button', { name: 'Tìm' }));
    await waitFor(() => expect(find).toHaveBeenCalledWith({ phone: '0912 345 678' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Chọn' }));
    expect(await screen.findByRole('heading', { name: 'Lịch thuê' })).toBeInTheDocument();
    expect(screen.getByText('Khách Vãng Lai')).toBeInTheDocument();
  });

  it('opens an account for a new customer', async () => {
    const create = vi.spyOn(opsApi, 'createCustomer').mockResolvedValue({ ...customer, phone: '0912345678' });
    stubBookingStep();
    show();
    const card = screen.getByRole('heading', { name: 'Khách mới' }).closest('section')!;
    await userEvent.type(within(card).getByLabelText(/Email/), 'khach@example.vn');
    await userEvent.type(within(card).getByLabelText(/Họ tên/), 'Khách Vãng Lai');
    await userEvent.type(within(card).getByLabelText(/Số điện thoại/), '0912345678');
    await userEvent.click(within(card).getByRole('button', { name: 'Tạo tài khoản' }));
    await waitFor(() => expect(create).toHaveBeenCalledWith({ email: 'khach@example.vn', full_name: 'Khách Vãng Lai', phone: '0912345678' }));
    expect(await screen.findByRole('heading', { name: 'Lịch thuê' })).toBeInTheDocument();
  });

  it('places the booking for the customer once the terms are ticked', async () => {
    vi.spyOn(opsApi, 'findCustomers').mockResolvedValue({ items: [customer] });
    const today = stubBookingStep();
    const place = vi.spyOn(opsApi, 'placeCounterBooking').mockResolvedValue({ id: 'b1', code: 'BK1' } as BookingDetail);
    show();
    await userEvent.type(screen.getByLabelText(/Email hoặc số điện thoại/), 'khach@example.vn');
    await userEvent.click(screen.getByRole('button', { name: 'Tìm' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Chọn' }));

    await userEvent.selectOptions(await screen.findByLabelText(/Gói thuê/), 'p1');
    await waitFor(() => expect(screen.getByRole('option', { name: '14:00 đến 18:00' })).toBeInTheDocument());
    await userEvent.selectOptions(screen.getByLabelText(/Khung giờ nhận/), 'afternoon');
    await userEvent.type(screen.getByLabelText('Tìm trang phục'), 'áo');
    await userEvent.click(within(screen.getByRole('heading', { name: 'Trang phục' }).closest('section')!).getByRole('button', { name: 'Tìm' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Chọn' }));
    await userEvent.selectOptions(await screen.findByLabelText(/^Size/), 'v-m');
    await userEvent.click(screen.getByRole('button', { name: 'Thêm vào đơn' }));

    const submit = await screen.findByRole('button', { name: 'Tạo đơn cho khách' });
    await waitFor(() => expect(screen.getAllByText('Áo dài (M) × 1').length).toBeGreaterThan(0));
    expect(submit).toBeDisabled();
    await userEvent.click(screen.getByLabelText(/Khách đã đọc và đồng ý điều khoản thuê \(bản 2026-12\)/));
    await userEvent.click(submit);
    await waitFor(() => expect(place).toHaveBeenCalled());
    expect(place.mock.calls[0]![0]).toMatchObject({
      customer_id: 'u-1', package_id: 'p1', pickup_date: today, slot_id: 'afternoon', outbound: 'STORE', return: 'STORE', accepted_terms: '2026-12',
      lines: [{ kind: 'ITEM', offering_id: 'i1', variant_id: 'v-m', quantity: 1 }],
    });
  });
});
