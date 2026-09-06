export type PageMount = (signal: AbortSignal) => void | (() => void);
const mounts = new Set<PageMount>();
let controller = new AbortController();
let cleanups: (() => void)[] = [];
export function registerPageMount(mount: PageMount) {
  mounts.add(mount);
  const cleanup = mount(controller.signal);
  if (cleanup) cleanups.push(cleanup);
}
export function unmountPage() {
  document.dispatchEvent(new CustomEvent('sedge:unmount'));
  controller.abort();
  for (const cleanup of cleanups) cleanup();
  cleanups = [];
}
export function mountPage() {
  controller = new AbortController();
  for (const mount of mounts) {
    const cleanup = mount(controller.signal);
    if (cleanup) cleanups.push(cleanup);
  }
  document.dispatchEvent(new CustomEvent('sedge:mount'));
}
