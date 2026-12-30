// Compile the server as a library. Its private worker prepares the exact bytes
// that go to the drawing engines. No process starts and no file is written.
include!(concat!(env!("RENDER_ROOT"), "/src/main.rs"));

pub fn prepare(route: &str, body: &[u8]) -> Vec<u8> {
    worker(route, body, Path::new("spec"), Path::new("drawing.svg"))
        .expect("valid corpus request")
        .input
}
