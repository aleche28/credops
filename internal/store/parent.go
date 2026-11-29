package store

import "database/sql"

// Parent is the application or service principal a credential or owner belongs to: exactly
// one of the two, as the schema requires. Build it with ApplicationParent or
// ServicePrincipalParent; the zero Parent has neither and is rejected.
type Parent struct {
	applicationID      ApplicationID
	servicePrincipalID ServicePrincipalID
}

// ApplicationParent is the parent for a credential or owner of an application.
func ApplicationParent(id ApplicationID) Parent { return Parent{applicationID: id} }

// ServicePrincipalParent is the parent for a credential or owner of a service principal.
func ServicePrincipalParent(id ServicePrincipalID) Parent {
	return Parent{servicePrincipalID: id}
}

// columns returns the application_id and service_principal_id values to bind: the parent's
// id in one, NULL in the other.
func (p Parent) columns() (applicationID, servicePrincipalID sql.NullInt64) {
	return sql.NullInt64{Int64: int64(p.applicationID), Valid: p.applicationID != 0},
		sql.NullInt64{Int64: int64(p.servicePrincipalID), Valid: p.servicePrincipalID != 0}
}
