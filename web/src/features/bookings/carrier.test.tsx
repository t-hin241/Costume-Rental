import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '../../components/feedback';
import { deliveryApi } from '../../lib/api/endpoints';
import type { DeliveryTask } from '../../lib/api/types';
import { DeliveryTaskCard } from './delivery';

const back: DeliveryTask = {
  id: 't2', booking_id: 'b1', booking_code: 'BK-1', customer_name: 'Khách Test', direction: 'RETURN', status: 'PICKUP_CONFIRMED',
  provider: 'ghn', shipment_code: 'GHN9', window_from: '2026-11-11T00:00:00Z', window_until: '2026-11-11T02:00:00Z',
  expected_at: null, picked_up_at: null, delivered_at: null, received_at: null, customer_fee: { amount: 30000, currency: 'VND' },
  address: { recipient_name: 'Khách Test', phone: '0911111111', line: '2 Đường B', ward_code: 'W1', ward_name: 'Phường Một' },
  attempts: [], gave_up_at: null, follow_up: null, closed_reason: '', replaces: null, replaced_by: null, failure_reason: '',
  actions: ['RECEIVE', 'RECORD_ITEMS', 'RECORD_FINAL_FEE'], can_collect_at_store: false, can_end_booking: false, awaiting_follow_up: false,
  complaint_id: null, carrier_fee_estimated: { amount: 25000, currency: 'VND' }, carrier_fee_final: null, to_book: false,
  items: [
    { asset_id: 'a1', asset_code: 'JK-M-1', lost: false, damaged: false },
    { asset_id: 'a2', asset_code: 'JK-M-2', lost: true, damaged: false },
  ],
};

beforeAll(() => {
  HTMLDialogElement.prototype.showModal ??= function showModal(this: HTMLDialogElement) { this.setAttribute('open', ''); };
  HTMLDialogElement.prototype.close ??= function close(this: HTMLDialogElement) { this.removeAttribute('open'); };
});

afterEach(() => vi.restoreAllMocks());

function show(task: DeliveryTask) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><DeliveryTaskCard task={task} showBooking /></MemoryRouter></ToastProvider></QueryClientProvider>);
}

describe('carrier loss, damage and fees (T05)', () => {
  it('records a lost item, offering only those not lost yet', async () => {
    const record = vi.spyOn(deliveryApi, 'recordItems').mockResolvedValue(back);
    show(back);
    expect(screen.getByText(/JK-M-2 mất/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Hãng làm mất/hỏng món' }));
    expect(screen.queryByRole('checkbox', { name: 'JK-M-2' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('checkbox', { name: 'JK-M-1' }));
    await userEvent.type(screen.getByRole('textbox'), 'hãng báo thất lạc');
    await userEvent.click(screen.getByRole('button', { name: 'Ghi nhận' }));
    await waitFor(() => expect(record).toHaveBeenCalledWith('t2', { outcome: 'LOST', asset_ids: ['a1'], reason: 'hãng báo thất lạc' }));
  });

  it('records the final fee as a whole number of đồng', async () => {
    const fee = vi.spyOn(deliveryApi, 'finalFee').mockResolvedValue(back);
    show(back);
    await userEvent.click(screen.getByRole('button', { name: 'Ghi cước thực tế' }));
    await userEvent.type(screen.getByRole('spinbutton'), '40000');
    await userEvent.click(screen.getByRole('button', { name: 'Lưu' }));
    await waitFor(() => expect(fee).toHaveBeenCalledWith('t2', { amount: 40000, currency: 'VND' }));
  });

  it('tells staff when a pickup is due to be booked', () => {
    show({ ...back, status: 'SCHEDULED', shipment_code: null, actions: ['RECORD_SHIPMENT'], to_book: true, items: [] });
    expect(screen.getByText('Cần đặt vận đơn lấy hàng')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Ghi cước thực tế' })).not.toBeInTheDocument();
  });
});
