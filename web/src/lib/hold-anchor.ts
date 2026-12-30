const userInput = ['wheel', 'touchstart', 'pointerdown', 'keydown'] as const;

/**
 * Scrolls to a section and keeps it there while the panels above it load their
 * data. It lets go at the first user input, or once `limit` milliseconds have
 * passed. Returns a function that lets go early.
 */
export function holdAnchor(target: Element, limit = 10_000): () => void {
  const observer = new ResizeObserver(() => target.scrollIntoView());
  const release = () => {
    observer.disconnect();
    clearTimeout(timer);
    for (const name of userInput) window.removeEventListener(name, release);
  };
  const timer = setTimeout(release, limit);
  for (const name of userInput) window.addEventListener(name, release, { passive: true });
  target.scrollIntoView();
  observer.observe(document.body);
  return release;
}
