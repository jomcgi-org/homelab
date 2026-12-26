// The message of a part whose data did not come. A drawn piece in the part keeps
// its place, and the message stands in it.
import {
  createContext,
  type ReactNode,
  useContext,
  useId,
  useLayoutEffect,
  useState,
} from "react";

interface Place {
  note: ReactNode;
  /** The piece that has the message, by its id. */
  holder: string | undefined;
  /** Offers a piece for the message. Returns the function that takes it back. */
  offer: (id: string) => () => void;
}
const NotePlace = createContext<Place | undefined>(undefined);
export const NoteProvider = NotePlace.Provider;

/** The pieces of a part that offer a place. The first one gets the message. */
export function useHolder() {
  const [offers, setOffers] = useState<readonly string[]>([]);
  const [offer] = useState(() => (id: string) => {
    setOffers((old) => [...old, id]);
    return () => setOffers((old) => old.filter((each) => each !== id));
  });
  return { holder: offers[0], offer };
}

/** The message for a drawn piece, if this one is its place. */
export function useNote(): ReactNode {
  const id = useId();
  const place = useContext(NotePlace);
  const offer = place?.offer;
  useLayoutEffect(() => offer?.(id), [offer, id]);
  return place?.holder === id ? place.note : undefined;
}
