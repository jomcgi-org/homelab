"""Lint fixture. Nothing imports it."""


class Runner:
    def run_once(self):
        return wait_for(1)


def wait_for(seconds):
    return seconds
