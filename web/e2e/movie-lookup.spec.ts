import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

test('an Owner looks up a movie, chooses the release year and monitors it', async ({ page, stack, network }) => {
  await signIn(page, stack);
  const lookup = region(page, 'Find movies');
  const lookupTitle = async (title: string) => {
    await lookup.getByLabel('Movie title').fill(title);
    await lookup.getByRole('button', { name: 'Search TMDb' }).click();
  };

  await lookupTitle('Depot Lights');
  await expect(lookup.getByRole('alert')).toContainText('credential');

  const credentials = region(page, 'Metadata sources');
  const tmdb = credentials.getByRole('form', { name: 'TMDB API key' });
  await tmdb.getByLabel('API key').fill(stack.tmdb.key);
  await tmdb.getByRole('button', { name: 'Save TMDB API key' }).click();
  await expect(credentials.getByRole('status')).toHaveText('TMDB override API key saved.');

  await lookupTitle('No match');
  await expect(lookup.getByRole('status')).toHaveText('No movies found.');

  await lookupTitle('Depot Lights');
  await expect(lookup.getByRole('button', { name: 'Monitor Depot Lights (2012)' })).toBeVisible();
  await lookup.getByRole('button', { name: 'Monitor Depot Lights (2024)' }).click();
  const movie = region(page, 'Depot Lights');
  await expect(movie.getByText('2024 · 1080p')).toBeVisible();
  await expect(movie.getByRole('button', { name: 'Search releases' })).toBeVisible();
  await expect(lookup.getByRole('button', { name: /Monitor Depot Lights/ })).toHaveCount(0);
  expect(stack.tmdb.fetchedMovieIds).toEqual([702]);

  await page.reload();
  await expect(movie.getByText('2024 · 1080p')).toBeVisible();
  await expectAccessible(page, 'dashboard with a monitored TMDb movie');
  await expectNoSecrets(page, network, [...stack.forbidden, stack.tmdb.key]);
});
