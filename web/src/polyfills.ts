// Polyfill Object.hasOwn before any ESM dependencies evaluate on older WebViews
// (e.g. embedded Chromium < 93 / older Safari).
if (typeof Object.hasOwn !== "function") {
  Object.defineProperty(Object, "hasOwn", {
    value: (obj: object, prop: PropertyKey) =>
      Object.prototype.hasOwnProperty.call(obj, prop),
    configurable: true,
    writable: true,
  });
}
