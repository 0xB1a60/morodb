import type { KeyRef } from './keys.ts';

// what the views that other ones link to are opened with
interface ViewArgs {
  browse: { kv: KeyRef };
  explain: { keys: KeyRef[]; filter: string };
  watch: { keys: KeyRef[] } | { keyspace: string | undefined; filter: string };
}

export type ViewName = 'browse' | 'lookup' | 'write' | 'watch' | 'explain' | 'snapshots' | 'settings';

interface BaseView {
  title: string;
  el: HTMLElement;
  badge?: HTMLElement;
  show?: () => unknown;
}

type View<N extends ViewName> = N extends keyof ViewArgs ? BaseView & { open: (args: ViewArgs[N]) => unknown } : BaseView;

const views: { [N in ViewName]?: View<N> } = {};
export function register<N extends ViewName>(name: N, view: View<N>): void {
  (views as Record<ViewName, BaseView>)[name] = view;
}
// go opens a view, args are handed to it
export function go<N extends keyof ViewArgs>(name: N, args: ViewArgs[N]): void {
  if (location.hash !== `#${name}`) location.hash = name;
  (views[name] as { open: (args: ViewArgs[N]) => unknown } | undefined)?.open(args);
}
export const allViews = (): [ViewName, BaseView][] => Object.entries(views) as [ViewName, BaseView][];
