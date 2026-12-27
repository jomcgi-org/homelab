import post from "virtual:blog/embervm";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostEmberVMPage() {
  return <BlogPost post={post} />;
}
