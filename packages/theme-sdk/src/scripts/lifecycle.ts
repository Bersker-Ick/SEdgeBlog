export type PageMount = (signal: AbortSignal) => void | (() => void);
const mounts = new Set<PageMount>();
let controller = new AbortController();
let cleanups: (() => void)[] = [];
export function registerPageMount(mount: PageMount) {
  if (mounts.has(mount)) return;
  mounts.add(mount);
  if (controller.signal.aborted) return;
  const cleanup = mount(controller.signal);
  if (cleanup) cleanups.push(cleanup);
}
export function unmountPage() {
  if (controller.signal.aborted) return;
  document.dispatchEvent(new CustomEvent('sedge:unmount'));
  controller.abort();
  for (const cleanup of cleanups) cleanup();
  cleanups = [];
}
export function mountPage() {
  // A repeated mount must release the old listeners and generated controls first.
  if (!controller.signal.aborted) unmountPage();
  controller = new AbortController();
  for (const mount of mounts) {
    const cleanup = mount(controller.signal);
    if (cleanup) cleanups.push(cleanup);
  }
  document.dispatchEvent(new CustomEvent('sedge:mount'));
}
