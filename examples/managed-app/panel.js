// Shown above the record list. Everybody who can open the app can read this file.
kintone.events.on("app.record.index.show", (event) => {
  const space = kintone.app.getHeaderSpaceElement();
  if (space && !space.hasChildNodes()) space.textContent = "Synthetic exercise";
  return event;
});
