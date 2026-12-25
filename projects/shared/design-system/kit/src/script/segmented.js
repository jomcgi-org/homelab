// Segmented: one button of the group is pressed.
Kit.piece(".seg", (group) => {
  group.addEventListener("click", ({ target }) => {
    const pressed = target.closest("button");
    if (!pressed || pressed.getAttribute("aria-pressed") === "true") return;
    for (const button of group.querySelectorAll("button"))
      button.setAttribute("aria-pressed", String(button === pressed));
    group.dispatchEvent(new Event("change", { bubbles: true }));
  });
});
