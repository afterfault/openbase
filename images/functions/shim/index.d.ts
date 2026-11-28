// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: Apache-2.0

export interface FunctionInvocationContext {
  session: { id: string; connectUrl: string; [key: string]: unknown };
  secrets: Record<string, string>;
  [key: string]: unknown;
}
export interface FunctionConfiguration {
  sessionConfig?: Record<string, unknown>;
  parametersSchema?: unknown;
}
export type FunctionHandler<P = any> = (context: FunctionInvocationContext, params: P) => unknown | Promise<unknown>;
export declare function defineFn<P = any>(name: string, handler: FunctionHandler<P>, config?: FunctionConfiguration): void;
declare const _default: { defineFn: typeof defineFn };
export default _default;
