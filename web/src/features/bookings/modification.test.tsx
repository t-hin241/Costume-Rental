import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '../../components/feedback';
import { ApiError } from '../../lib/api/client';
import { bookingApi, catalogApi, modificationApi, storeApi } from '../../lib/api/endpoints';
import type { BookingDetail, Modification, OfferingDetail, StoreInfo } from '../../lib/api/types';
import { ChangeDialog, ModificationCard } from './modification';

const vnd = (amount: number) => ({ amount, currency: 'VND' as const });

const change: Modification = {
  id: 'm1', booking_id: 'b1', status: 'AWAITING_PAYMENT', kinds: ['EXTENSION'], reason: 'thêm 2 ngày', store_fault: false, self_service: false,
  requested_by: 'Bạn', created_at: '2026-11-10T01:00:00Z', package_before: '1 ngày', package_after: '3 ngày',
  due_at_before: '2026-11-11T01:00:00Z', due_at_after: '2026-11-13T01:00:00Z', lines: [],
  rent_before: vnd(50_000), rent_after: vnd(130_000), security_before: vnd(300_000), security_after: vnd(300_000),
  rent_delta: vnd(80_000), security_delta: vnd(0), required_payment: vnd(80_000), paid: vnd(0), due_rent: vnd(80_000), due_security: vnd(0),
  hold_expires_at: '2099-01-01T00:00:00Z', quoted_at: '2026-11-10T01:05:00Z', decided_at: null, decision_note: null, actions: ['cancel'],
};

const booking = {
  id: 'b1', code: 'BK-1', status: 'CONFIRMED', package_label: '1 ngày', actions: ['modify'], modification: null,
  lines: [{
    id: 'L1', kind: 'ITEM', offering_id: 'jacket', slug: 'ao-khoac', choice: { variant_id: 'jacket-m', selections: {} }, name: 'Áo khoác',
    image: null, selection: 'Size M', quantity: 1, list_rent: vnd(50_000), discount: vnd(0), rent: vnd(50_000), security: vnd(300_000),
  }],
} as unknown as BookingDetail;

const store = { payment_instructions: 'Chuyển khoản tới tài khoản cửa hàng.', payment_methods: ['CASH', 'BANK_TRANSFER'] } as unknown as StoreInfo;

const jacket = {
  id: 'jacket', kind: 'ITEM', slug: 'ao-khoac', name: 'Áo khoác', components: [],
  variants: [{ id: 'jacket-m', sku: 'JK-M', size: 'M', color: '', status: 'ACTIVE' }, { id: 'jacket-l', sku: 'JK-L', size: 'L', color: '', status: 'ACTIVE' }],
} as unknown as OfferingDetail;

// jsdom has no modal dialogs.
beforeAll(() => {
  HTMLDialogElement.prototype.showModal ??= function showModal(this: HTMLDialogElement) { this.setAttribute('open', ''); };
  HTMLDialogElement.prototype.close ??= function close(this: HTMLDialogElement) { this.removeAttribute('open'); };
});

afterEach(() => vi.restoreAllMocks());

function show(ui: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter>{ui}</MemoryRouter></ToastProvider></QueryClientProvider>);
}

describe('ModificationCard', () => {
  it('offers the customer only what the server allows and says what to pay', async () => {
    vi.spyOn(storeApi, 'info').mockResolvedValue(store);
    show(<ModificationCard booking={booking} modification={change} staff={false} />);
    expect(screen.getByRole('button', { name: 'Rút yêu cầu' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Xác nhận thay đổi' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Thu phần chênh' })).not.toBeInTheDocument();
    expect(await screen.findByText(/Chuyển khoản tới tài khoản cửa hàng/)).toBeInTheDocument();
    expect(screen.getByText(/Thanh toán thêm 80\.000/)).toBeInTheDocument();
  });

  it('lets staff take the increase, tagged with the change', async () => {
    vi.spyOn(storeApi, 'info').mockResolvedValue(store);
    const pay = vi.spyOn(bookingApi, 'recordPayment').mockResolvedValue(booking);
    show(<ModificationCard booking={booking} modification={{ ...change, actions: ['record_payment', 'reject'] }} staff />);
    expect(screen.queryByRole('button', { name: 'Rút yêu cầu' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Thu phần chênh' }));
    await userEvent.click(screen.getByRole('button', { name: 'Ghi nhận' }));
    await waitFor(() => expect(pay).toHaveBeenCalled());
    const [, body] = pay.mock.calls[0] as [string, Parameters<typeof bookingApi.recordPayment>[1]];
    expect(body.modification_ref).toBe('m1');
    expect(body.portions).toEqual([{ bucket: 'RENTAL', amount: vnd(80_000) }]);
  });

  it('shows the confirmation only when the server offers it', () => {
    show(<ModificationCard booking={booking} modification={{ ...change, status: 'QUOTED', required_payment: vnd(0), actions: ['confirm', 'cancel'] }} staff={false} />);
    expect(screen.getByRole('button', { name: 'Xác nhận thay đổi' })).toBeInTheDocument();
  });
});

describe('ChangeDialog', () => {
  it('sends the change to the store when the customer may not price it', async () => {
    vi.spyOn(catalogApi, 'packages').mockResolvedValue([]);
    vi.spyOn(catalogApi, 'offering').mockResolvedValue(jacket);
    const request = vi.spyOn(modificationApi, 'request')
      .mockRejectedValueOnce(new ApiError({ status: 403, code: 'rentals.self_service_closed' }))
      .mockResolvedValueOnce({ ...change, status: 'REQUESTED' });
    show(<ChangeDialog booking={booking} mode="modify" staff={false} onClose={() => undefined} />);
    await userEvent.selectOptions(await screen.findByRole('combobox', { name: 'Size' }), 'jacket-l');
    await userEvent.click(screen.getByRole('button', { name: 'Xem báo giá và giữ hàng' }));
    expect(await screen.findByText(/Đã quá hạn tự sửa đơn trực tuyến/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Gửi yêu cầu cho cửa hàng' }));
    await waitFor(() => expect(request).toHaveBeenCalledTimes(2));
    expect(request.mock.calls[0]?.[1]).toMatchObject({ quote: true, changes: [{ line_id: 'L1', kind: 'ITEM', offering_id: 'jacket', variant_id: 'jacket-l' }] });
    expect(request.mock.calls[1]?.[1]).toMatchObject({ quote: false });
    expect(request.mock.calls[0]?.[1]).not.toHaveProperty('store_fault');
  });
});
