import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '../../components/feedback';
import { accountApi } from '../../lib/api/endpoints';
import type { ClosureRequest } from '../../lib/api/types';
import { PersonalData } from './PersonalData';

beforeAll(() => {
  HTMLDialogElement.prototype.showModal ??= function showModal(this: HTMLDialogElement) { this.setAttribute('open', ''); };
  HTMLDialogElement.prototype.close ??= function close(this: HTMLDialogElement) { this.removeAttribute('open'); };
});

afterEach(() => vi.restoreAllMocks());

function show() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><PersonalData /></MemoryRouter></ToastProvider></QueryClientProvider>);
}

const request: ClosureRequest = { id: 'c1', status: 'REQUESTED', requested_at: '2026-12-08T03:00:00Z', decided_at: null, note: '' };

describe('PersonalData (D50)', () => {
  it('links the export and says why the account cannot close yet', async () => {
    vi.spyOn(accountApi, 'closure').mockResolvedValue({ request: null, blockers: ['OPEN_BOOKING'] });
    show();
    expect(screen.getByRole('link', { name: /Tải dữ liệu của tôi/ })).toHaveAttribute('href', expect.stringContaining('/api/v1/me/data-export'));
    expect(await screen.findByText('Còn đơn chưa xong')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Yêu cầu đóng tài khoản' })).not.toBeInTheDocument();
  });

  it('asks for confirmation before sending the request, and lets it be withdrawn', async () => {
    const closure = vi.spyOn(accountApi, 'closure').mockResolvedValue({ request: null, blockers: [] });
    const send = vi.spyOn(accountApi, 'requestClosure').mockResolvedValue(request);
    show();
    await userEvent.click(await screen.findByRole('button', { name: 'Yêu cầu đóng tài khoản' }));
    expect(send).not.toHaveBeenCalled();
    closure.mockResolvedValue({ request, blockers: [] });
    await userEvent.click(screen.getByRole('button', { name: 'Gửi yêu cầu' }));
    await waitFor(() => expect(send).toHaveBeenCalled());
    expect(await screen.findByRole('button', { name: 'Rút yêu cầu' })).toBeInTheDocument();
    expect(screen.getByText('Chờ cửa hàng xử lý')).toBeInTheDocument();
  });
});
