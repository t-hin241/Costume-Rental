import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '../../components/feedback';
import { ApiError } from '../../lib/api/client';
import { bookingApi, opsApi } from '../../lib/api/endpoints';
import type { BookingDetail, BookingSummary, ContactNote, OpsAlerts } from '../../lib/api/types';
import Alerts from '../ops/Alerts';
import { ContactNoteDialog, ReplaceAssetDialog } from './late';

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

const summary = (id: string, code: string) => ({
  id, code, pickup_at: '2026-11-12T08:00:00Z', due_at: '2026-11-13T08:00:00Z', customer: { id: 'c', name: 'Khách', email: '', phone: '' },
}) as unknown as BookingSummary;

const note: ContactNote = { id: 'n1', outcome: 'UNREACHABLE', note: 'gọi 2 lần', actor: 'Nhân viên A', at: '2026-11-10T05:00:00Z' };

describe('ReplaceAssetDialog', () => {
  it('sends the reason and explains what to do when nothing is free', async () => {
    const replace = vi.spyOn(bookingApi, 'replaceAsset').mockRejectedValue(new ApiError({ status: 409, code: 'rentals.no_replacement_asset' }));
    show(<ReplaceAssetDialog bookingId="b1" allocationId="al1" label="Áo khoác M" onClose={() => undefined} />);
    await userEvent.type(screen.getByRole('textbox'), 'khóa kéo hỏng');
    await userEvent.click(screen.getByRole('button', { name: 'Đổi tài sản' }));
    await waitFor(() => expect(replace).toHaveBeenCalledWith('b1', 'al1', 'khóa kéo hỏng'));
    expect(await screen.findByText(/Không còn tài sản cùng size/)).toBeInTheDocument();
  });
});

describe('ContactNoteDialog', () => {
  it('needs an outcome and sends the note', async () => {
    const save = vi.spyOn(bookingApi, 'noteContact').mockResolvedValue(note);
    const onClose = vi.fn();
    show(<ContactNoteDialog bookingId="b1" onClose={onClose} />);
    expect(screen.getByRole('button', { name: 'Lưu' })).toBeDisabled();
    await userEvent.click(screen.getByRole('radio', { name: 'Không liên lạc được' }));
    await userEvent.type(screen.getByRole('textbox'), ' gọi 2 lần ');
    await userEvent.click(screen.getByRole('button', { name: 'Lưu' }));
    await waitFor(() => expect(save).toHaveBeenCalledWith('b1', 'UNREACHABLE', 'gọi 2 lần'));
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });
});

describe('Alerts', () => {
  const alerts: OpsAlerts = {
    overdue: [],
    conflicts: [{
      kind: 'LATE_DELIVERY', overdue_booking: summary('b1', 'BK-1'), asset_code: 'JK-M-1', item_name: 'Áo khoác', last_contact: null,
      endangered: [
        { booking: summary('b2', 'BK-2'), allocation_id: 'al2', actions: ['replace_asset'], last_contact: note },
        { booking: summary('b3', 'BK-3'), allocation_id: null, actions: [], last_contact: null },
      ],
    }],
  };

  it('labels a late delivery, shows the last contact and offers a swap only where the server allows', async () => {
    vi.spyOn(opsApi, 'alerts').mockResolvedValue(alerts);
    const replace = vi.spyOn(bookingApi, 'replaceAsset').mockResolvedValue({} as BookingDetail);
    show(<Alerts />);
    expect(await screen.findByText('Giao muộn')).toBeInTheDocument();
    expect(screen.getByText('gọi 2 lần')).toBeInTheDocument();
    const swaps = screen.getAllByRole('button', { name: 'Đổi tài sản' });
    expect(swaps).toHaveLength(1);
    await userEvent.click(swaps[0] as HTMLElement);
    await userEvent.type(screen.getByRole('textbox'), 'áo đang ở chỗ khách');
    await userEvent.click(screen.getAllByRole('button', { name: 'Đổi tài sản' }).at(-1) as HTMLElement);
    await waitFor(() => expect(replace).toHaveBeenCalledWith('b2', 'al2', 'áo đang ở chỗ khách'));
  });
});
