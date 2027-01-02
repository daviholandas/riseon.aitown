import type { BoardItem } from './shell.js';
export interface CreateOptions { repos: string[]; onCreated?: (created: unknown) => void }
export interface ConfirmOptions { title: string; body: string; preview?: { title: string; markdown: string } | null; confirmLabel?: string; danger?: boolean }
export interface CloseOptions { item: BoardItem; withoutStaging?: boolean }
export type DialogRequest =
  | { id: number; kind: 'create'; options: CreateOptions }
  | { id: number; kind: 'confirm'; options: ConfirmOptions }
  | { id: number; kind: 'close'; options: CloseOptions };
export function subscribeDialogs(listener: () => void): () => void;
export function getDialogs(): DialogRequest[];
export function resolveDialog(id: number, result: unknown): void;
export function openCreateItemDialog(options: CreateOptions): Promise<unknown>;
export function confirmDialog(options: ConfirmOptions): Promise<boolean>;
export function closeTaskDialog(options: CloseOptions): Promise<{ outcome: string; closePr: boolean; withoutStaging: boolean } | null>;
