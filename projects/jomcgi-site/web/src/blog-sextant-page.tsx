import post from "virtual:blog/sextant";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostSextantPage() {
  return <BlogPost post={post} />;
}
