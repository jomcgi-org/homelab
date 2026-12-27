import post from "virtual:blog/trips";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostTripsPage() {
  return <BlogPost post={post} />;
}
