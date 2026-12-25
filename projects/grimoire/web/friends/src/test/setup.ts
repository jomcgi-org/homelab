import { cleanup, configure } from "@testing-library/react";
import { afterEach } from "vitest";
import { signIn } from "../app/signIn";

// The default wait of one second is too short on a busy CI executor. A wait
// returns when its element is there, so a test that passes is not slower.
configure({ asyncUtilTimeout: 5_000 });

afterEach(() => {
  cleanup();
  signIn.reset();
});
