package cli

import "context"

// The fleet commands are the platform's administrative layer: they decide
// who may use which sandbox. They are for administrators only.
//
// The platform is the authority — it refuses the request itself, with
// admin_required — and the command line does one thing of its own: it makes
// the commands **not exist** for an ordinary account, in the help and in
// the dispatch alike. Anything else would tell the account that the concept
// is there and it is being kept out, which is a lot more than it needs to
// know.

// adminStatus asks the platform whether the current project is an
// administrator.
//
// Two results, because "no" and "nobody answered" are different things to
// keep track of, even though both mean "not an administrator" here:
//
//   - admin: the project may run the administrative commands.
//   - known: the platform answered, so the answer is worth something.
//
// A platform that cannot be reached knows nothing: known is false. So does
// a machine with no project — and a machine with no project is not asked
// to make one here: `tnt help` must not create anything.
func (g *globals) adminStatus(ctx context.Context, env *Env) (admin bool, known bool) {
	cred, err := credentialFor(env, g.project)
	if err != nil {
		return false, false
	}

	conn, err := g.openProject(ctx, env, cred)
	if err != nil {
		return false, false
	}
	defer conn.close()

	project, err := conn.client.CurrentProject(ctx)
	if err != nil {
		return false, false
	}
	return project.Admin, true
}

// isAdmin reports whether the current project is an administrator.
//
// When the platform cannot answer, the answer is "no": the command line
// does not hand out administrative commands on a guess, and the platform
// refuses them anyway when it does answer.
func (g *globals) isAdmin(ctx context.Context, env *Env) bool {
	admin, known := g.adminStatus(ctx, env)
	return known && admin
}
