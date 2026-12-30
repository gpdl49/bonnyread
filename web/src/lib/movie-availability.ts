import type { Schema } from './api';

export const minimumAvailabilityLabels: Record<Schema['MovieMinimumAvailability'], string> = {
  announced: 'Announced',
  in_cinemas: 'In cinemas',
  released: 'Released'
};

export function movieAvailabilityText(on?: string) {
  if (!on) return 'Availability date unknown';
  return `Available on ${new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeZone: 'UTC' }).format(new Date(on))}`;
}
