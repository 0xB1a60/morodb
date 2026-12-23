const views = {};
export const register = (name, v) => { views[name] = v; };
// go opens a view, args are handed to it
export function go(name, args) {
  if (location.hash !== `#${name}`) location.hash = name;
  if (args) views[name].open(args);
}
export const allViews = views;
