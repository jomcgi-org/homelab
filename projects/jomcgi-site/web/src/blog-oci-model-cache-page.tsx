import post from "virtual:blog/oci-model-cache";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostOciModelCachePage() {
  return <BlogPost post={post} />;
}
