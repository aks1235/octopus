import { QueryClient } from '@tanstack/react-query';

// queryClient 管理整个前端应用共享的查询缓存和请求状态。
export const queryClient = new QueryClient({
    defaultOptions: {
        queries: {
            staleTime: 60 * 1000,
            refetchOnWindowFocus: false,
        },
    },
});

type RequestOptions = {
    method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';
    body?: unknown;
    dispatchUnauthorized?: boolean;
    signal?: AbortSignal;
};

export class ApiError extends Error {
    status: number;

    constructor(status: number, message: string) {
        super(message);
        this.name = 'ApiError';
        this.status = status;
    }
}

export const apiUnauthorizedEvent = 'api:unauthorized';

let apiKey: string | null = null;

export function setAPIKey(value: string | null) {
    apiKey = value;
}

// pendingConfirm 让并发的多个 401 共用同一次确认请求。
// 凭据真失效时页面上往往有十几个轮询同时在跑, 不合并就会一次打出十几发校验请求。
let pendingConfirm: Promise<boolean> | null = null;

// confirmUnauthorized 在收到 401 后再问一次认证接口, 确认凭据是否真的失效。
//
// 直接登出会删掉「信任此设备」的 30 天凭据, 而 401 未必来自凭据本身: 后端重启窗口、
// 某个接口自身的权限问题都可能回 401。只有认证接口也 401/403 才认账, 网络错误与 5xx
// 一律当作未失效 —— 与 user.ts 里 checkAuth 的口径保持一致。
function confirmUnauthorized(): Promise<boolean> {
    if (pendingConfirm) return pendingConfirm;
    pendingConfirm = (async () => {
        const headers = new Headers();
        if (apiKey) headers.set('Authorization', `Bearer ${apiKey}`);
        try {
            const response = await fetch(apiKey ? '/api/v1/apikey/login' : '/api/v1/user/status', {
                method: 'GET',
                headers,
                credentials: 'include',
            });
            return response.status === 401 || response.status === 403;
        } catch {
            return false;
        }
    })().finally(() => {
        pendingConfirm = null;
    });
    return pendingConfirm;
}

// dispatchIfUnauthorized 是 401 的统一出口: 先确认, 确认失效才通知上层登出。
async function dispatchIfUnauthorized(): Promise<void> {
    if (typeof window === 'undefined') return;
    if (await confirmUnauthorized()) window.dispatchEvent(new Event(apiUnauthorizedEvent));
}

export async function apiRequest<T>(path: string, options: RequestOptions = {}): Promise<T> {
    const headers = new Headers(options.body === undefined ? undefined : { 'Content-Type': 'application/json' });
    if (apiKey) headers.set('Authorization', `Bearer ${apiKey}`);

    const response = await fetch(path, {
        method: options.method ?? 'GET',
        headers,
        body: options.body === undefined ? undefined : JSON.stringify(options.body),
        credentials: 'include',
        signal: options.signal,
    });
    const data = await response.json().catch(() => null) as { message?: string; data?: T } | null;
    if (!response.ok) {
        if (response.status === 401 && options.dispatchUnauthorized !== false) {
            await dispatchIfUnauthorized();
        }
        throw new ApiError(response.status, data?.message || `Request failed: ${response.status}`);
    }
    return data?.data as T;
}

export async function apiStreamRequest(path: string, body: unknown, signal?: AbortSignal): Promise<Response> {
    const headers = new Headers({ 'Content-Type': 'application/json' });
    if (apiKey) headers.set('Authorization', `Bearer ${apiKey}`);
    const response = await fetch(path, {
        method: 'POST',
        headers,
        body: JSON.stringify(body),
        credentials: 'include',
        signal,
    });
    if (!response.ok) {
        const data = await response.json().catch(() => null) as { message?: string } | null;
        if (response.status === 401) await dispatchIfUnauthorized();
        throw new ApiError(response.status, data?.message || `Request failed: ${response.status}`);
    }
    return response;
}
