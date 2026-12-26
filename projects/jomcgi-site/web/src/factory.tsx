import { FactoryPage, KIND_PAGES } from "./factory-page";
import { mount } from "./mount";

// The root element of each HTML entry names the kind of page that it holds.
const Page =
  KIND_PAGES[document.documentElement.dataset.factory ?? ""] ?? FactoryPage;
mount(<Page />);
