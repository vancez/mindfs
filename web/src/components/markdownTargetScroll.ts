export function shouldScrollMarkdownTarget(
  lastScrolledKey: string,
  scrollKey: string,
  lastTargetAvailable: boolean,
  targetAvailable: boolean,
): boolean {
  return (
    lastScrolledKey !== scrollKey || lastTargetAvailable !== targetAvailable
  );
}
