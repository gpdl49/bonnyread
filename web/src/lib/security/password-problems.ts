import { APIError } from '$lib/api';

/** Matches the API `password_breached` problem (IAM-022). */
export const breachedPasswordMessage =
  'This password appears in a list of breached passwords. Choose a different one.';

export function breachedPasswordProblem(error: unknown) {
  return error instanceof APIError && error.problem?.code === 'password_breached'
    ? (error.problem.detail || breachedPasswordMessage)
    : '';
}