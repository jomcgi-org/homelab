"""Exercise factory social flows in a disposable Authentik database."""

from base64 import b32decode
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from threading import Event
from datetime import timedelta
from time import sleep, time
from types import SimpleNamespace
from unittest.mock import patch
from urllib.parse import parse_qs, urlparse

from django.db import connections
from requests import Session
from django.test import Client
from django.urls import reverse
from django.utils.timezone import now

from authentik.blueprints.v1.importer import Importer
from authentik.core.models import Application, AuthenticatedSession, Group, User
from authentik.policies.denied import AccessDeniedResponse
from authentik.policies.engine import PolicyEngine
from authentik.sources.oauth.clients.oauth2 import OAuth2Client
from authentik.stages.authenticator.oath import totp
from authentik.stages.invitation.models import Invitation

for filename in (
    "factory-auth.yaml",
    "factory-kubectl.yaml",
    "factory-social.yaml",
    "bosun-apply.yaml",
):
    importer = Importer.from_string(
        (Path("/fixture/factory-blueprints") / filename).read_text()
    )
    if filename == "factory-social.yaml":
        # An unreconciled item must keep the entire social blueprint pending.
        path = Path("/run/factory-social")
        for provider in ("github", "google", "discord"):
            (path / provider).mkdir(exist_ok=True)
            for key in ("client-id", "client-secret"):
                if provider == "discord" and key == "client-secret":
                    # 2026.5.6 can raise while it logs an unresolved entry,
                    # instead of returning False. Either way it is not valid.
                    try:
                        pending_valid = importer.validate()[0]
                    except Exception:
                        pending_valid = False
                    assert not pending_valid
                (path / provider / key).write_text("fixture")
        importer = Importer.from_string(
            (Path("/fixture/factory-blueprints") / filename).read_text()
        )
    # The worker applies Authentik's default blueprints in the background, so
    # an object a factory blueprint looks up can appear a little later.
    # Until then 2026.5.6 can raise while it logs an unresolved !KeyOf (such
    # as edge-app), so a raise counts as not valid yet.
    for _ in range(30):
        try:
            valid, logs = importer.validate()
        except Exception as error:
            valid, logs = False, [error]
        if valid:
            break
        sleep(2)
        importer = Importer.from_string(
            (Path("/fixture/factory-blueprints") / filename).read_text()
        )
    assert valid, (filename, [str(log) for log in logs][:5])
    assert importer.apply(), filename


def sessions(username):
    # The authentik_session cookie is not a plain session key, so the test
    # client cannot read the server session; count signed-in sessions.
    return AuthenticatedSession.objects.filter(user__username=username).count()


def callback(
    browser,
    identifier,
    email="friend@example.org",
    provider="discord",
    guilds=(),
    verified=True,
):
    profile = {
        "id": identifier,
        "username": "friend",
        "email": email,
        "verified_email" if provider == "google" else "verified": verified,
        "name": "Friend",
    }
    with (
        patch.object(
            OAuth2Client, "get_access_token", return_value={"access_token": "fixture"}
        ),
        patch.object(OAuth2Client, "get_profile_info", return_value=profile),
        # discord-properties reads the user's servers; no test reaches Discord.
        patch.object(
            Session,
            "get",
            return_value=SimpleNamespace(
                status_code=200, json=lambda: [{"id": g} for g in guilds]
            ),
        ),
    ):
        return browser.get(f"/source/oauth/callback/{provider}/")


def executor(flow):
    return reverse(
        "authentik_api:flow-executor", kwargs={"flow_slug": f"factory-social-{flow}"}
    )


def advance(browser, response, choose_totp=True):
    # Silent stages redirect back to the same executor URL. Each redirect
    # consumes a stage, so Django's generic redirect-cycle check is unsuitable.
    for _ in range(20):
        if response.status_code != 302:
            assert response.status_code == 200
            challenge = response.json()
            options = challenge.get("configuration_stages") or []
            if (
                choose_totp
                and challenge["component"] == "ak-stage-authenticator-validate"
                and options
                and not challenge.get("device_challenges")
            ):
                # MFA setup offers a passkey or TOTP; these tests enrol TOTP.
                stage = next(
                    option
                    for option in options
                    if option["meta_model_name"].endswith("authenticatortotpstage")
                )
                response = browser.post(
                    response.request["PATH_INFO"],
                    {
                        "component": challenge["component"],
                        "selected_stage": stage["pk"],
                    },
                    content_type="application/json",
                )
                continue
            return challenge
        response = browser.get(response.url)
    raise AssertionError("Flow did not reach a challenge or complete")


def submit_code(browser, url, component, device):
    code = str(totp(device.bin_key, digits=device.digits)).zfill(device.digits)
    response = browser.post(
        url, {"component": component, "code": code}, content_type="application/json"
    )
    return advance(browser, response)


def finish_setup(browser, url, challenge):
    # The setup device lives in the server session; read its secret from the
    # otpauth:// URL the challenge gives the user's authenticator app.
    query = parse_qs(urlparse(challenge["config_url"]).query)
    secret = query["secret"][0]
    device = SimpleNamespace(
        bin_key=b32decode(secret + "=" * (-len(secret) % 8)),
        digits=int(query.get("digits", ["6"])[0]),
        step=int(query.get("period", ["30"])[0]),
    )
    completed = submit_code(browser, url, challenge["component"], device)
    return device, completed


def exercise():
    browser = Client(HTTP_HOST="localhost")
    assert callback(browser, "42").status_code == 302
    completed = advance(browser, browser.get(executor("enrollment")))
    assert completed["component"] == "xak-flow-redirect"
    assert completed["final_redirect"]
    assert completed["to"] == "/source/oauth/login/discord/"
    assert sessions("discord-42") == 0
    user = User.objects.get(username="discord-42")
    assert not user.groups.exists()

    waiting = Client(HTTP_HOST="localhost")
    pending = callback(waiting, "42")
    assert isinstance(pending, AccessDeniedResponse)
    assert b"pending a group grant" in pending.content
    assert sessions("discord-42") == 0
    for slug in ("factory-edge", "factory-kubectl"):
        engine = PolicyEngine(Application.objects.get(slug=slug), user)
        assert not engine.build().result.passing

    viewers = Group.objects.get(name="factory-kube-viewers")
    user.groups.add(viewers)

    # Close the first MFA prompt. The next callback must find the original
    # connection, even in a new browser with no flow plan or session.
    url = executor("authentication")
    for _ in range(2):
        browser = Client(HTTP_HOST="localhost")
        assert callback(browser, "42").status_code == 302
        challenge = advance(browser, browser.get(url))
        assert challenge["component"] == "ak-stage-authenticator-totp"
        assert sessions("discord-42") == 0
    device, _ = finish_setup(browser, url, challenge)
    user = User.objects.get(username="discord-42")
    assert sessions("discord-42") == 1
    user.groups.remove(viewers)
    browser = Client(HTTP_HOST="localhost")
    assert callback(browser, "42").status_code == 302
    url = executor("authentication")
    challenge = advance(browser, browser.get(url))
    assert challenge["component"] == "ak-stage-authenticator-validate"
    assert sessions("discord-42") == 1

    # TOTP replay protection requires a fresh counter after enrollment.
    sleep(device.step - time() % device.step + 1)
    submit_code(browser, url, challenge["component"], device)
    assert sessions("discord-42") == 2

    browser = Client(HTTP_HOST="localhost")
    assert isinstance(callback(browser, "43"), AccessDeniedResponse)
    assert not User.objects.filter(username="discord-43").exists()
    assert sessions("discord-43") == 0


exercise()


def exercise_competing_enrollments():
    first = Client(HTTP_HOST="localhost")
    second = Client(HTTP_HOST="localhost")
    email = "race@example.org"
    assert callback(first, "51", email).status_code == 302
    assert callback(second, "52", email.upper(), "google").status_code == 302
    accounts = User.objects.filter(email__iexact=email)
    assert not accounts.exists()

    url = executor("enrollment")
    inserted = Event()
    release = Event()
    save = User.save

    def pause_after_insert(user, *args, **kwargs):
        creating = user._state.adding and user.username == "discord-51"
        result = save(user, *args, **kwargs)
        if creating:
            inserted.set()
            assert release.wait(30), "Timed out waiting for competing enrollment"
        return result

    def finish_first():
        try:
            return advance(first, first.get(url))
        finally:
            connections.close_all()

    with patch.object(User, "save", pause_after_insert), ThreadPoolExecutor(1) as pool:
        first_result = pool.submit(finish_first)
        try:
            assert inserted.wait(30), "First enrollment did not reach its insert"
            assert not accounts.exists()
            denied = advance(second, second.get(url))
            assert not accounts.exists()
        finally:
            release.set()
        assert first_result.result()["to"] == "/source/oauth/login/discord/"
    assert denied["component"] == "ak-stage-access-denied"
    assert denied["error_message"] == (
        "An account already uses this email. Sign in with that account instead."
    )
    assert accounts.get().username == "discord-51"


exercise_competing_enrollments()


def exercise_application():
    browser = Client(HTTP_HOST="localhost")
    url = reverse("authentik_api:flow-executor", kwargs={"flow_slug": "bosun-apply"})
    start = advance(browser, browser.get(url))
    assert start["to"] == "/source/oauth/login/discord/"
    for flow in ("enrollment", "authentication"):
        assert callback(browser, "44", "applicant@example.org").status_code == 302
        challenge = advance(browser, browser.get(executor(flow)))
        if flow == "enrollment":
            assert challenge["to"] == start["to"]
    assert challenge["component"] == "ak-stage-authenticator-totp"
    _, completed = finish_setup(browser, executor("authentication"), challenge)
    assert completed["final_redirect"]
    assert completed["to"] == "/bosun/application-complete"
    user = User.objects.get(username="discord-44")
    assert sessions(user.username) == 1
    assert list(user.all_groups().values_list("name", flat=True)) == [
        "bosun-applicants"
    ]
    edge = Application.objects.get(slug="factory-edge")
    assert not PolicyEngine(edge, user).build().result.passing

    user.groups.set([Group.objects.get(name="discord-operators")])
    assert not User.objects.get(pk=user.pk).is_superuser
    user.groups.set([Group.objects.get(name="authentik Admins")])
    assert {"discord-operators", "bosun-member"} <= set(
        user.all_groups().values_list("name", flat=True)
    )


exercise_application()


def exercise_server_groups():
    # Discord sign-in sets the discord-<server-id> groups to the user's
    # allowlisted servers, adds and removes them at each sign-in, and leaves
    # other groups alone.
    homelab, second = "1501965852042330302", "1512814732392927463"
    browser = Client(HTTP_HOST="localhost")
    joined = (homelab, second, "999999999999999999")
    assert (
        callback(browser, "61", "member@example.org", guilds=joined).status_code == 302
    )
    advance(browser, browser.get(executor("enrollment")))
    user = User.objects.get(username="discord-61")
    assert sorted(user.groups.values_list("name", flat=True)) == [
        "discord-" + homelab,
        "discord-" + second,
    ]
    edge = Application.objects.get(slug="factory-edge")
    assert PolicyEngine(edge, user).build().result.passing
    assert (
        not PolicyEngine(Application.objects.get(slug="factory-kubectl"), user)
        .build()
        .result.passing
    )

    viewers = Group.objects.get(name="factory-kube-viewers")
    user.groups.add(viewers)
    url = executor("authentication")
    browser = Client(HTTP_HOST="localhost")
    assert (
        callback(browser, "61", "member@example.org", guilds=(second,)).status_code
        == 302
    )
    challenge = advance(browser, browser.get(url))
    assert challenge["component"] == "ak-stage-authenticator-totp"
    finish_setup(browser, url, challenge)
    assert sorted(user.groups.values_list("name", flat=True)) == [
        "discord-" + second,
        "factory-kube-viewers",
    ]
    marked = Group.objects.get(name="discord-" + second)
    assert marked.attributes["discord_server_id"] == second


exercise_server_groups()


def exercise_unverified_discord():
    # Discord users without a verified email can enroll and sync server groups.
    # Unverified addresses are dropped so multiple accounts coexist and cannot
    # claim an existing email or a household invitation.
    homelab = "1501965852042330302"
    inviter = User.objects.create(username="unverified-discord-inviter")
    Invitation.objects.create(
        name="discord-unverified-invite",
        created_by=inviter,
        expires=now() + timedelta(days=7),
        fixed_data={"household_email": "unverified-discord@example.org"},
    )
    for identifier, email in (
        ("91", "member@example.org"),
        ("92", "unverified-discord@example.org"),
    ):
        browser = Client(HTTP_HOST="localhost")
        response = callback(
            browser,
            identifier,
            email=email,
            guilds=(homelab,),
            verified=False,
        )
        assert response.status_code == 302
        completed = advance(browser, browser.get(executor("enrollment")))
        assert completed["component"] == "xak-flow-redirect", completed
        user = User.objects.get(username="discord-" + identifier)
        assert user.email == ""
        assert list(user.groups.values_list("name", flat=True)) == [
            "discord-" + homelab
        ]

    # Without a server group, the unverified email cannot claim the invite.
    browser = Client(HTTP_HOST="localhost")
    response = callback(
        browser,
        "93",
        email="unverified-discord@example.org",
        guilds=(),
        verified=False,
    )
    assert response.status_code == 302
    advance(browser, browser.get(executor("enrollment")))
    assert isinstance(
        callback(
            Client(HTTP_HOST="localhost"),
            "93",
            email="unverified-discord@example.org",
            guilds=(),
            verified=False,
        ),
        AccessDeniedResponse,
    )
    assert Invitation.objects.filter(name="discord-unverified-invite").exists()
    Invitation.objects.filter(name="discord-unverified-invite").delete()


exercise_unverified_discord()


def exercise_mfa_waiver():
    # A listed Discord ID signs in without MFA while every group is a
    # discord-<server-id> group. An unlisted user still sets up TOTP, and
    # any other grant brings MFA back for the listed user.
    homelab = "1501965852042330302"
    exempt = Group.objects.get(name="factory-mfa-exempt")
    exempt.attributes["discord_ids"] = [*exempt.attributes["discord_ids"], "71"]
    exempt.save()
    url = executor("authentication")
    for identifier in ("71", "72"):
        browser = Client(HTTP_HOST="localhost")
        email = f"waiver{identifier}@example.org"
        response = callback(browser, identifier, email, guilds=(homelab,))
        assert response.status_code == 302
        advance(browser, browser.get(executor("enrollment")))
        browser = Client(HTTP_HOST="localhost")
        response = callback(browser, identifier, email, guilds=(homelab,))
        assert response.status_code == 302
        result = advance(browser, browser.get(url))
        if identifier == "71":
            assert result["component"] == "xak-flow-redirect", result
            assert sessions("discord-71") == 1
        else:
            assert result["component"] == "ak-stage-authenticator-totp", result
            assert sessions("discord-72") == 0

    user = User.objects.get(username="discord-71")
    user.groups.add(Group.objects.get(name="factory-kube-viewers"))
    browser = Client(HTTP_HOST="localhost")
    assert (
        callback(browser, "71", "waiver71@example.org", guilds=(homelab,)).status_code
        == 302
    )
    assert advance(browser, browser.get(url))["component"] == (
        "ak-stage-authenticator-totp"
    )
    assert sessions("discord-71") == 1


exercise_mfa_waiver()


def exercise_household_invite():
    # An invitation with a household_email lets that verified Google address
    # through to MFA, then adds household and deletes the invitation.
    inviter = User.objects.create(username="household-inviter")

    def invite(name, email, expires=timedelta(days=7)):
        return Invitation.objects.create(
            name=name,
            created_by=inviter,
            expires=now() + expires,
            fixed_data={"household_email": email},
        )

    def enroll(identifier, email, verified=True):
        browser = Client(HTTP_HOST="localhost")
        response = callback(browser, identifier, email, "google", verified=verified)
        assert response.status_code == 302
        advance(browser, browser.get(executor("enrollment")))
        return User.objects.get(username="google-" + identifier)

    def sign_in(identifier, email, verified=True):
        browser = Client(HTTP_HOST="localhost")
        return browser, callback(
            browser, identifier, email, "google", verified=verified
        )

    household = Group.objects.get(name="household")
    url = executor("authentication")

    # The account exists before the invitation: no groups, pending access.
    user = enroll("81", "invitee@example.org")
    assert not user.groups.exists()
    assert isinstance(sign_in("81", "invitee@example.org")[1], AccessDeniedResponse)

    # An unverified address and a different address are not matched.
    invite("invitee", "Invitee@Example.org")
    assert isinstance(
        sign_in("81", "invitee@example.org", verified=False)[1], AccessDeniedResponse
    )
    other = enroll("82", "other@example.org")
    assert isinstance(sign_in("82", "other@example.org")[1], AccessDeniedResponse)
    assert not other.groups.exists()

    # MFA setup offers a passkey and TOTP.
    browser, response = sign_in("81", "invitee@example.org")
    picker = advance(browser, browser.get(url), choose_totp=False)
    assert picker["component"] == "ak-stage-authenticator-validate", picker
    assert sorted(o["meta_model_name"] for o in picker["configuration_stages"]) == [
        "authentik_stages_authenticator_totp.authenticatortotpstage",
        "authentik_stages_authenticator_webauthn.authenticatorwebauthnstage",
    ]

    # The matching address reaches MFA; the grant comes after it.
    browser, response = sign_in("81", "invitee@example.org")
    assert response.status_code == 302
    challenge = advance(browser, browser.get(url))
    assert challenge["component"] == "ak-stage-authenticator-totp", challenge
    assert not User.objects.get(pk=user.pk).groups.exists()
    finish_setup(browser, url, challenge)
    assert sessions("google-81") == 1
    assert list(user.groups.values_list("name", flat=True)) == ["household"]
    assert not Invitation.objects.filter(name="invitee").exists()

    # The used invitation grants nothing on a later sign-in.
    user.groups.remove(household)
    browser, response = sign_in("81", "invitee@example.org")
    challenge = advance(browser, browser.get(url))
    assert challenge["component"] == "ak-stage-authenticator-validate", challenge
    assert not user.groups.exists()

    # An expired invitation grants nothing.
    late = enroll("83", "late@example.org")
    invite("late", "late@example.org", expires=timedelta(minutes=-1))
    assert isinstance(sign_in("83", "late@example.org")[1], AccessDeniedResponse)
    assert not late.groups.exists()


exercise_household_invite()


def exercise_passkey_authentication():
    from authentik.stages.authenticator_webauthn.models import WebAuthnDevice

    # default-authentication-flow links to the passkey flow and preserves the
    # application query string.
    browser = Client(HTTP_HOST="localhost")
    default_url = reverse(
        "authentik_api:flow-executor",
        kwargs={"flow_slug": "default-authentication-flow"},
    )
    ident = advance(
        browser,
        browser.get(default_url + "?query=next%3D%2Fapplication%2Fo%2Fauthorize%2F"),
    )
    assert ident["component"] == "ak-stage-identification", ident
    assert ident["passwordless_url"].startswith(
        "/if/flow/factory-passkey-authentication/"
    )

    passkey_url = reverse(
        "authentik_api:flow-executor",
        kwargs={"flow_slug": "factory-passkey-authentication"},
    )

    def attempt(user):
        device = WebAuthnDevice.objects.create(
            user=user,
            name="Passkey",
            confirmed=True,
            credential_id=f"cred-{user.username}",
            public_key="pub",
            rp_id="localhost",
        )
        client = Client(HTTP_HOST="localhost")
        challenge = advance(client, client.get(passkey_url))
        assert challenge["component"] == "ak-stage-authenticator-validate", challenge
        (webauthn_challenge,) = challenge["device_challenges"]
        assert webauthn_challenge["device_class"] == "webauthn"
        assert webauthn_challenge["challenge"]["userVerification"] == "required"
        with patch(
            "authentik.stages.authenticator_validate.stage.validate_challenge_webauthn",
            return_value=device,
        ):
            response = client.post(
                passkey_url,
                {
                    "component": challenge["component"],
                    "webauthn": {"id": device.credential_id},
                },
                content_type="application/json",
            )
            return advance(client, response)

    # A household account signs in with its passkey.
    household_user = User.objects.create_user(
        username="passkey-household", email="passkey-household@example.org"
    )
    household_user.groups.add(Group.objects.get(name="household"))
    result = attempt(household_user)
    assert result["component"] == "xak-flow-redirect", result
    assert sessions("passkey-household") == 1

    # An account with a Discord server group is denied so server sync stays on
    # Discord sign-in.
    discord_user = User.objects.create_user(
        username="passkey-discord", email="passkey-discord@example.org"
    )
    discord_user.groups.add(Group.objects.get(name="discord-1501965852042330302"))
    denied = attempt(discord_user)
    assert denied["component"] == "ak-stage-access-denied", denied
    assert "Sign in with Discord" in denied["error_message"]
    assert sessions("passkey-discord") == 0


exercise_passkey_authentication()
