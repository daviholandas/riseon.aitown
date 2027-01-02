export interface ToastNotice { id: number; message: string; tone: string; leaving: boolean }
export interface Notices { toasts: ToastNotice[]; announcements: { id: number; message: string }[] }
export function acknowledgeNotice(id: number): void;
export function subscribeNotices(listener: () => void): () => void;
export function getNotices(): Notices;
export function setToastPaused(id: number, source: 'pointer' | 'focus', paused: boolean): void;
export function showToast(message: string, tone?: string): void;
export function announce(message: string): void;
