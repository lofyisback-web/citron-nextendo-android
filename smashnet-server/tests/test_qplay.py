# Prueba del laboratorio QPLAY (servidor arrancado con -qplay-lab), por el protocolo real.
# Con -qplay-lab APAGADO, pasar "apagado" como 2º argumento: comprueba que QMAKE/QPLAY no hacen nada.
#
# Flujo: A busca el ID QMAKE (se inscribe), crea una arena 1v1 pública sin contraseña.
# C, un jugador cualquiera, no la ve en la búsqueda normal. B busca el ID QPLAY y recibe la
# sala de A con su ID REAL. C busca QPLAY y no recibe nada (está reservada para B), y si
# intenta entrar a la fuerza, el servidor se lo impide. B entra.
import anyio, struct, sys
import test_arenas as T
from nintendo.nex import matchmaking, common, streams

PID_C = 333333333333333
APAGADO = len(sys.argv) > 2 and sys.argv[2] == "apagado"

async def by_id(client, code):
    # Método 56 de Smash: "buscar arena por ID" (mismo formato que test_ssbu55_56.py).
    body = code.encode() + b"\0"
    inner = struct.pack("<H", len(body)) + body + b"\0" * 8
    r = await client.request(109, 56, b"\0" + struct.pack("<I", len(inner)) + inner)
    return streams.StreamIn(r, client.settings).list(matchmaking.MatchmakeSession)

def join_param(gid):
    j = matchmaking.JoinMatchmakeSessionParam()
    j.gid = gid; j.participants = []; j.gid_for_participation_check = 0; j.options = 0
    j.behavior = 0; j.user_password = ""; j.system_password = ""; j.join_message = ""
    j.num_participants = 1; j.extra_participants = 0
    return j

async def main():
    async with T.backend.connect(T.cfg(), T.HOST, 443) as beA, T.backend.connect(T.cfg(), T.HOST, 443) as beB, \
               T.backend.connect(T.cfg(), T.HOST, 443) as beC:
        nA, nB, nC = T.Notifs("A"), T.Notifs("B"), T.Notifs("C")  # escuchar los avisos del servidor
        async with beA.login(str(T.PID_A), auth_info=T.auth(), servers=[nA]) as A, \
                   beB.login(str(T.PID_B), auth_info=T.auth(), servers=[nB]) as B, \
                   beC.login(str(PID_C), auth_info=T.auth(), servers=[nC]) as C:
            await T.register(A, "10.0.0.1", 50001); await T.register(B, "10.0.0.2", 50002); await T.register(C, "10.0.0.3", 50003)
            mA, mB, mC = (matchmaking.MatchmakeExtensionClient(x) for x in (A, B, C))

            # 1) A se inscribe buscando QMAKE: la respuesta vacía es intencional.
            assert len(await by_id(A, "QMAKE")) == 0
            print("1) A buscó QMAKE (respuesta vacía) ✔")

            # 2) A crea una arena 1v1 pública, abierta y sin contraseña.
            p = matchmaking.CreateMatchmakeSessionParam()
            s = p.session
            s.min_participants = 2; s.max_participants = 2; s.game_mode = 7; s.description = "1v1"
            s.flags = 0xA00; s.open_participation = True; s.matchmake_system = 1  # Anybody
            s.participation_policy = 8  # OpenParticipation
            p.additional_participants = []; p.gid_for_participation_check = 0; p.options = 0
            p.join_message = ""; p.num_participants = 1
            arena = await mA.create_matchmake_session_with_param(p)
            print(f"2) A creó la arena {arena.id} (ID real {arena.codeword})")

            # 3) La búsqueda normal de C (método 52) no muestra la oferta mientras está en QPLAY.
            crit = matchmaking.MatchmakeSessionSearchCriteria(); crit.range = common.ResultRange(0, 50)
            visible = [x.id for x in await mC.browse_matchmake_session_no_holder_no_result_range(crit)]
            if APAGADO:
                assert arena.id in visible, visible
                assert len(await by_id(B, "QPLAY")) == 0
                print("   QPLAY apagado: la arena se ve normal y QPLAY no devuelve nada ✔")
                print("TODO OK (apagado)")
                return
            assert arena.id not in visible, visible
            print("3) C no ve la oferta en la búsqueda normal ✔")

            # 4) B busca QPLAY y recibe la sala de A con su ID real.
            got = await by_id(B, "QPLAY")
            assert len(got) == 1 and got[0].id == arena.id and got[0].codeword == arena.codeword, got
            assert got[0].session_key == b"", "no debe filtrar la clave de sesión"
            print(f"4) B buscó QPLAY y recibió la arena {got[0].id} con ID real {got[0].codeword} ✔")

            # 5) C busca QPLAY: no hay otra oferta libre. Si intenta entrar a la fuerza, se le niega.
            assert len(await by_id(C, "QPLAY")) == 0
            try:
                await mC.join_matchmake_session_with_param(join_param(arena.id))
                raise AssertionError("C no debería poder entrar en una sala reservada")
            except AssertionError:
                raise
            except Exception as e:
                print(f"5) C no recibe oferta y no puede colarse ({type(e).__name__}) ✔")

            # 6) B entra.
            joined = await mB.join_matchmake_session_with_param(join_param(arena.id))
            assert joined.num_participants == 2
            print("6) B entró: 2/2 jugadores ✔")
    print("TODO OK")

if __name__ == "__main__":
    import traceback
    try:
        anyio.run(main)
    except BaseException as e:
        while isinstance(e, BaseExceptionGroup):
            e = e.exceptions[0]
        print("FALLO:", type(e).__name__, e); traceback.print_tb(e.__traceback__, limit=-3); sys.exit(1)
