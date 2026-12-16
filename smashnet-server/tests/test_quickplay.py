# Prueba de Quickplay (MatchmakeExtension 40, AutoMatchmakeWithParam) con jugadores simulados:
# A pide quickplay y crea una sesión; B pide quickplay con el mismo modo y cae en la de A;
# A recibe el aviso de que B entró; C pide quickplay con OTRO modo y NO cae en la de A.
import anyio, ssl, sys
from anynet import tls as _tls
_o = _tls.TLSContext._make_client_context
def _nv(self):
    c = _o(self); c.check_hostname = False; c.verify_mode = ssl.CERT_NONE; return c
_tls.TLSContext._make_client_context = _nv

from nintendo.nex import backend, settings, authentication, matchmaking, secure, common, notification

HOST = sys.argv[1] if len(sys.argv) > 1 else "127.0.0.1"
PID_A, PID_B, PID_C = 111111111111111, 222222222222222, 333333333333333

def cfg():
    s = settings.load("switch"); s.configure("9587602b", 40603, 40); return s

def auth():
    i = authentication.AuthenticationInfo(); i.token = "x"; i.ngs_version = 4; i.token_type = 2; i.server_version = 0; return i

class Notifs(notification.NotificationServer):
    def __init__(self, name):
        super().__init__(); self.name = name; self.events = []; self.ev = anyio.Event()
    async def process_notification_event(self, client, event):
        print(f"  [{self.name}] AVISO tipo={event.type} param1={event.param1} param2={event.param2}")
        self.events.append(event); self.ev.set()

async def register(client, ip, port):
    sc = secure.SecureConnectionClient(client)
    url = common.StationURL(scheme="prudp", address=ip, port=port, natf=0, natm=0, type=3, pl=2, sid=15, stream=10, PID=0, CID=0)
    await sc.register([url])

def qp_param(game_mode, msg=""):
    p = matchmaking.AutoMatchmakeParam()
    p.session.min_participants = 2; p.session.max_participants = 4
    p.session.game_mode = game_mode; p.session.description = f"Quickplay modo {game_mode}"
    p.session.flags = 0xA00  # como Smash
    p.participants = []; p.gid_for_participation_check = 0
    p.options = 0; p.join_message = msg; p.num_participants = 1
    p.search_criteria = []; p.target_gids = []
    return p

async def main():
    nA, nB, nC = Notifs("A"), Notifs("B"), Notifs("C")
    async with backend.connect(cfg(), HOST, 443) as beA, backend.connect(cfg(), HOST, 443) as beB, backend.connect(cfg(), HOST, 443) as beC:
        async with beA.login(str(PID_A), auth_info=auth(), servers=[nA]) as A, \
                   beB.login(str(PID_B), auth_info=auth(), servers=[nB]) as B, \
                   beC.login(str(PID_C), auth_info=auth(), servers=[nC]) as C:
            await register(A, "10.0.0.1", 50001)
            await register(B, "10.0.0.2", 50002)
            await register(C, "10.0.0.3", 50003)
            mA, mB, mC = (matchmaking.MatchmakeExtensionClient(x) for x in (A, B, C))

            # 1) A pide quickplay: no hay nada abierto, crea la sesión y queda de anfitrión.
            rA = await mA.auto_matchmake_with_param_postpone(qp_param(2))
            gid = rA.id
            print(f"1) A: quickplay creó la sesión {gid}, dueño={rA.owner == PID_A}, jugadores={rA.num_participants}")
            assert rA.owner == PID_A and rA.num_participants == 1
            with anyio.fail_after(3):
                await nA.ev.wait()   # aviso de su propia entrada (Smash lo espera)
            print("   A recibió el aviso de su propia entrada ✔")
            nA.ev = anyio.Event()

            # 2) B pide quickplay con el MISMO modo: debe caer en la sesión de A.
            rB = await mB.auto_matchmake_with_param_postpone(qp_param(2, "hola"))
            print(f"2) B: quickplay cayó en la sesión {rB.id}, jugadores={rB.num_participants}, dueño={rB.owner == PID_A}")
            assert rB.id == gid, f"B debería caer en {gid}, cayó en {rB.id}"
            assert rB.num_participants == 2 and rB.owner == PID_A
            with anyio.fail_after(5):
                await nA.ev.wait()   # A se entera de que entró B
            print("   emparejados en la misma sesión y A recibió el aviso ✔")

            # 3) C pide quickplay con OTRO modo: no debe mezclarse con la de A.
            rC = await mC.auto_matchmake_with_param_postpone(qp_param(9))
            print(f"3) C (modo distinto): sesión {rC.id}, dueño={rC.owner == PID_C}")
            assert rC.id != gid, "C no debería caer en la sesión de otro modo"
            assert rC.owner == PID_C and rC.num_participants == 1
            print("   modos distintos quedan separados ✔")

            # 4) La sesión de quickplay NO aparece en el listado de Battle Arenas (método 52).
            crit = matchmaking.MatchmakeSessionSearchCriteria(); crit.range = common.ResultRange(0, 50); crit.game_mode = "2"
            listed = await mC.browse_matchmake_session_no_holder_no_result_range(crit)
            print(f"4) Battle Arenas visibles con modo 2: {[s.id for s in listed]} (debe estar vacío)")
            assert all(s.id != gid for s in listed), "quickplay no debe salir en el listado de arenas"
            print("   quickplay oculto del listado de arenas ✔")
    print("TODO OK")

if __name__ == "__main__":
    import traceback
    try:
        anyio.run(main)
    except BaseException as e:
        while isinstance(e, BaseExceptionGroup):
            e = e.exceptions[0]
        print("FALLO:", type(e).__name__, e)
        traceback.print_tb(e.__traceback__, limit=-4)
        sys.exit(1)
