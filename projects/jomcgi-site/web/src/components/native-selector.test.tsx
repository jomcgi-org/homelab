import { fireEvent, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { Root } from "../root";
import { NativeSelector } from "./NativeSelector";

it("labels the native picker and returns the empty option unchanged", () => {
  const onChange = vi.fn();
  const { container } = render(
    <Root>
      <NativeSelector
        label="Place"
        value="west"
        options={[
          { value: "", label: "Anywhere" },
          { value: "west", label: "West" },
        ]}
        onChange={onChange}
      />
    </Root>,
  );
  const picker = screen.getByRole("combobox", { name: "Place" });
  fireEvent.change(picker, { target: { value: "" } });
  expect(onChange).toHaveBeenCalledWith("");
  expect(container.querySelector("[style]")).toBeNull();
});
