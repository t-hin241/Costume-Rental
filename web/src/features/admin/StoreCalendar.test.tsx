import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '../../components/feedback';
import { adminApi } from '../../lib/api/endpoints';
import type { StoreCalendarAdmin } from '../../lib/api/types';
import StoreCalendar from './StoreCalendar';

beforeAll(() => {
  HTMLDialogElement.prototype.showModal ??= function showModal(this: HTMLDialogElement) { this.setAttribute('open', ''); };
  HTMLDialogElement.prototype.close ??= function close(this: HTMLDialogElement) { this.removeAttribute('open'); };
});

afterEach(() => vi.restoreAllMocks());

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><StoreCalendar /></MemoryRouter></ToastProvider></QueryClientProvider>);
}

const calendar: StoreCalendarAdmin = {
  timezone: 'Asia/Ho_Chi_Minh',
  slots: [{ kind: 'COUNTER', weekday: 2, id: 'morning', start: '09:00', end: '12:00' }],
  closures: [{ date: '2099-02-06', reason: 'Mùng 1 Tết' }],
  recurring_closures: [{ date: '09-02', reason: 'Quốc khánh' }],
  affected_bookings: [{
    id: 'b1', code: 'BK-1', status: 'CONFIRMED', pickup_at: '2099-02-05T02:00:00Z', due_at: '2099-02-06T02:00:00Z', on_pickup: false, on_due: true,
  }],
};

describe('StoreCalendar (T11)', () => {
  it('lists closures and the bookings staff must reschedule', async () => {
    vi.spyOn(adminApi, 'storeCalendar').mockResolvedValue(calendar);
    show();
    expect(await screen.findByRole('link', { name: 'BK-1' })).toHaveAttribute('href', '/ops/bookings/b1');
    expect(screen.getByText(/\(ngày nghỉ\)/)).toBeInTheDocument();
    expect(screen.getByText('Mùng 1 Tết')).toBeInTheDocument();
    expect(screen.getByText('Ngày 02/09')).toBeInTheDocument();
    expect(screen.getByText('09:00–12:00')).toBeInTheDocument();
  });

  it('adds a closure with the reason customers see', async () => {
    vi.spyOn(adminApi, 'storeCalendar').mockResolvedValue({ ...calendar, closures: [], affected_bookings: [] });
    const add = vi.spyOn(adminApi, 'addClosure').mockResolvedValue({ closure: { date: '2099-04-16', reason: 'Giỗ Tổ' }, affected_bookings: [] });
    show();
    const card = (await screen.findByRole('heading', { name: 'Ngày nghỉ theo từng năm' })).closest('section')!;
    const form = within(card);
    await userEvent.type(form.getByLabelText(/Ngày nghỉ/), '2099-04-16');
    await userEvent.type(form.getByLabelText(/Lý do khách thấy/), 'Giỗ Tổ');
    await userEvent.click(form.getByRole('button', { name: 'Thêm ngày nghỉ' }));
    await waitFor(() => expect(add).toHaveBeenCalledWith(false, { date: '2099-04-16', reason: 'Giỗ Tổ' }));
  });

  it('asks for a reason before reopening a date', async () => {
    vi.spyOn(adminApi, 'storeCalendar').mockResolvedValue(calendar);
    const remove = vi.spyOn(adminApi, 'removeClosure').mockResolvedValue(undefined);
    show();
    const card = (await screen.findByRole('heading', { name: 'Ngày nghỉ hằng năm' })).closest('section')!;
    await userEvent.click(within(card).getByRole('button', { name: 'Bỏ ngày nghỉ' }));
    expect(remove).not.toHaveBeenCalled();
    const dialog = await screen.findByRole('dialog');
    await userEvent.type(within(dialog).getByRole('textbox'), 'Mở bán dịp lễ');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Bỏ ngày nghỉ' }));
    await waitFor(() => expect(remove).toHaveBeenCalledWith(true, '09-02', 'Mở bán dịp lễ'));
  });
});
