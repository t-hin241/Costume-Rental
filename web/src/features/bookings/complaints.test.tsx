import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '../../components/feedback';
import { complaintApi } from '../../lib/api/endpoints';
import type { BookingDetail, Complaint } from '../../lib/api/types';
import { ComplaintDialog, ComplaintList } from './complaints';

beforeAll(() => {
  HTMLDialogElement.prototype.showModal ??= function showModal(this: HTMLDialogElement) { this.setAttribute('open', ''); };
  HTMLDialogElement.prototype.close ??= function close(this: HTMLDialogElement) { this.removeAttribute('open'); };
});

afterEach(() => vi.restoreAllMocks());

function show(ui: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter>{ui}</MemoryRouter></ToastProvider></QueryClientProvider>);
}

const booking = {
  id: 'b1', code: 'BK-1', actions: ['complain'], complaints: [],
  items: [{ asset_id: 'a1', asset_code: 'JK-M-1', name: 'Áo khoác', variant_label: 'M', state: 'WITH_CUSTOMER' }],
} as unknown as BookingDetail;

const open: Complaint = {
  id: 'c1', booking_id: 'b1', kind: 'MISSING_ITEM', status: 'OPEN', items: [{ asset_id: 'a1', asset_code: 'JK-M-1' }],
  description: 'không thấy áo', evidence: [], raised_by: 'CUSTOMER', raised_at: '2026-11-10T03:00:00Z', fault: null,
  decided_at: null, decision_note: '', credit: null, shipments: [], actions: [],
};

describe('ComplaintDialog', () => {
  it('needs a photo for a damaged item and sends the uploaded names', async () => {
    const upload = vi.spyOn(complaintApi, 'uploadEvidence').mockResolvedValue({ name: 'p1.png', url: '/api/v1/evidence/p1.png' });
    const raise = vi.spyOn(complaintApi, 'raise').mockResolvedValue(booking);
    show(<ComplaintDialog booking={booking} onClose={() => undefined} />);
    await userEvent.click(screen.getByRole('radio', { name: 'Hỏng khi nhận' }));
    await userEvent.click(screen.getByRole('checkbox', { name: /Áo khoác/ }));
    await userEvent.type(screen.getByRole('textbox'), 'rách tay áo');
    expect(screen.getByRole('button', { name: 'Gửi báo sự cố' })).toBeDisabled();
    await userEvent.upload(screen.getByLabelText('Thêm ảnh'), new File(['x'], 'a.png', { type: 'image/png' }));
    await waitFor(() => expect(upload).toHaveBeenCalled());
    await userEvent.click(await screen.findByRole('button', { name: 'Gửi báo sự cố' }));
    await waitFor(() => expect(raise).toHaveBeenCalledWith('b1', { kind: 'DAMAGED_ON_ARRIVAL', asset_ids: ['a1'], description: 'rách tay áo', evidence: ['p1.png'] }));
  });
});

describe('ComplaintList', () => {
  it('shows the customer no decisions, and the refund once made', () => {
    show(<ComplaintList complaints={[{ ...open, status: 'RESOLVED_REFUND', decision_note: 'hết áo M', credit: { amount: 50_000, currency: 'VND' } }]} />);
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
    expect(screen.getByText(/hết áo M/)).toBeInTheDocument();
    expect(screen.getByText(/50\.000/)).toBeInTheDocument();
  });

  it('accepts a missing item without a collection', async () => {
    const accept = vi.spyOn(complaintApi, 'accept').mockResolvedValue(booking);
    show(<ComplaintList complaints={[{ ...open, actions: ['accept', 'reject'] }]} />);
    expect(screen.queryByRole('button', { name: 'Giao bù' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Chấp nhận' }));
    expect(screen.queryByText('Thu hồi món lỗi')).not.toBeInTheDocument();
    await userEvent.type(screen.getByRole('textbox'), 'hãng làm rơi');
    await userEvent.selectOptions(screen.getByRole('combobox'), 'CARRIER');
    await userEvent.click(screen.getAllByRole('button', { name: 'Chấp nhận' }).at(-1) as HTMLElement);
    await waitFor(() => expect(accept).toHaveBeenCalledWith('c1', { fault: 'CARRIER', note: 'hãng làm rơi' }));
  });
});
