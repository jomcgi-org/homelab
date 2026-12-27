import post from "virtual:blog/ships";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostShipsPage() {
  return <BlogPost post={post} />;
}
