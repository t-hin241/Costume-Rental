import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '../../components/feedback';
import { ApiError } from '../../lib/api/client';
import { authApi } from '../../lib/api/endpoints';
import type { Session } from '../../lib/api/types';
import Security from './Security';

const auth = vi.hoisted(() => ({ value: { session: null as Session | null } }));
vi.mock('../../lib/auth', async (original) => ({ ...await original<typeof import('../../lib/auth')>(), useAuth: () => auth.value }));

beforeAll(() => {
  HTMLDialogElement.prototype.showModal ??= function showModal(this: HTMLDialogElement) { this.setAttribute('open', ''); };
  HTMLDialogElement.prototype.close ??= function close(this: HTMLDialogElement) { this.removeAttribute('open'); };
});

afterEach(() => vi.restoreAllMocks());

const session = (mfa: boolean): Session => ({ status: 'authenticated', user_id: 'u', roles: ['finance'], permissions: [], mfa, expires_at: '' });

function show(mfa: boolean) {
  auth.value = { session: session(mfa) };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><Security /></MemoryRouter></ToastProvider></QueryClientProvider>);
}

describe('Security: new recovery codes (D59)', () => {
  it('is offered only once the second factor is on', () => {
    show(false);
    expect(screen.queryByRole('button', { name: 'Tạo lại mã khôi phục' })).not.toBeInTheDocument();
  });

  it('sends the password and the app code, then shows the new codes once', async () => {
    const regenerate = vi.spyOn(authApi, 'mfaRecoveryCodes').mockResolvedValue({ recovery_codes: ['AAAA-BBBB', 'CCCC-DDDD'] });
    show(true);
    await userEvent.click(screen.getByRole('button', { name: 'Tạo lại mã khôi phục' }));
    await userEvent.type(screen.getByLabelText(/Mật khẩu hiện tại/, { selector: 'dialog input' }), 'secret password');
    await userEvent.type(screen.getByLabelText(/Mã 6 số từ ứng dụng xác thực/), ' 123456 ');
    await userEvent.click(screen.getByRole('button', { name: 'Tạo mã mới' }));
    expect(regenerate).toHaveBeenCalledWith('secret password', '123456');
    expect(await screen.findByText('AAAA-BBBB')).toBeInTheDocument();
    expect(screen.getByText('Mã chỉ hiện một lần')).toBeInTheDocument();
  });

  it('explains a refusal and keeps the dialog open', async () => {
    vi.spyOn(authApi, 'mfaRecoveryCodes').mockRejectedValue(new ApiError({ status: 400, code: 'identity.invalid_mfa_code' }));
    show(true);
    await userEvent.click(screen.getByRole('button', { name: 'Tạo lại mã khôi phục' }));
    await userEvent.type(screen.getByLabelText(/Mật khẩu hiện tại/, { selector: 'dialog input' }), 'secret password');
    await userEvent.type(screen.getByLabelText(/Mã 6 số từ ứng dụng xác thực/), '000000');
    await userEvent.click(screen.getByRole('button', { name: 'Tạo mã mới' }));
    expect(await screen.findByText('Mã xác thực không đúng hoặc đã được dùng.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Tạo mã mới' })).toBeInTheDocument();
  });
});
